// kt: a small TUI for day-to-day Kubernetes chores (restart, logs, secrets,
// port-forwards, shell). It shells out to kubectl, so it uses whatever auth
// and kubeconfig you already have.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// version is stamped at build time: -ldflags "-X main.version=<tag>".
var version = "dev"

var prog *tea.Program

var (
	accent   = lipgloss.Color("39")
	dim      = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	errStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	okStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("78"))
	warn     = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	tabOn    = lipgloss.NewStyle().Background(lipgloss.Color("63")).Foreground(lipgloss.Color("230")).Padding(0, 1)
	tabOff   = lipgloss.NewStyle().Foreground(lipgloss.Color("244")).Padding(0, 1)
	selRow   = lipgloss.NewStyle().Foreground(accent).Bold(true)
)

type mode int

const (
	modeBrowse mode = iota
	modePick
	modeInput
	modeConfirm
	modeText
	modeSecret
	modeLogs
	modeForwards
	modeLinks
	modeMulti
)

const (
	maxLogLines  = 5000
	chromeHeight = 5 // header (2) + footer (3) around the browser list
)

var sinceOpts = []string{"5m", "1h", "24h", "all"}

// ---- messages ----

type (
	itemsMsg struct {
		s     scope
		k     int
		items []item
		err   error
	}
	tickMsg time.Time
	doneMsg struct {
		text    string
		err     error
		refresh bool
	}
	textMsg struct {
		title, body string
		err         error
	}
	secretMsg struct {
		name string
		keys []string
		vals map[string][]byte
		err  error
	}
	pickMsg struct {
		what  string
		items []string
		err   error
	}
	logMsg struct {
		lv     *logView
		st     *logStream
		lines  []string
		closed bool
	}
	fwdMsg   struct{}
	linksMsg struct {
		title string
		links []link
		err   error
	}
	canCreateMsg struct {
		ok  bool
		err error
	}
	fwdSvcMsg struct {
		svcs []item
		err  error
	}
)

// ---- picker items ----

type strItem string

func (s strItem) Title() string       { return string(s) }
func (s strItem) Description() string { return "" }
func (s strItem) FilterValue() string { return string(s) }

// ---- sub-views ----

type secretView struct {
	name  string
	keys  []string
	vals  map[string][]byte
	cur   int
	off   int
	shown map[string]bool
}

type logView struct {
	title  string
	k      kind
	it     item
	since  int
	st     *logStream
	lines  []string
	vp     viewport.Model
	follow bool
	wrap   bool
}

func (lv *logView) refresh(w int) {
	var b strings.Builder
	for i, l := range lv.lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		if lv.wrap {
			b.WriteString(ansi.Wrap(l, w, ""))
		} else {
			b.WriteString(ansi.Truncate(l, w, "…"))
		}
	}
	lv.vp.SetContent(b.String())
	if lv.follow {
		lv.vp.GotoBottom()
	}
}

type forward struct {
	mu     sync.Mutex
	target string
	ports  string
	cancel context.CancelFunc
	last   string
	done   bool
}

func (f *forward) snapshot() (last string, done bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last, f.done
}

// ---- model ----

type model struct {
	s    scope
	w, h int
	mode mode

	kind    int
	list    list.Model
	loading bool

	pick     list.Model
	pickWhat string

	input      textinput.Model
	inputLabel string
	inputFn    func(string) tea.Cmd

	confirmMsg string
	confirmFn  func() tea.Cmd

	vp      viewport.Model
	vpTitle string

	sec  *secretView
	logs *logView

	links   *linkView
	multi   *multiView
	fwds    []*forward
	fwdSvcs []item
	fwdCur  int
	envTgt  *envTarget

	status    string
	statusErr bool
}

func newModel(s scope) *model {
	d := list.NewDefaultDelegate()
	d.SetSpacing(0)
	d.Styles.SelectedTitle = d.Styles.SelectedTitle.Foreground(accent).BorderForeground(accent)
	d.Styles.SelectedDesc = d.Styles.SelectedDesc.Foreground(lipgloss.Color("67")).BorderForeground(accent)

	l := list.New(nil, d, 0, 0)
	l.SetShowTitle(false)
	l.SetShowHelp(false)
	l.DisableQuitKeybindings()
	l.SetStatusBarItemName("item", "items")
	l.Filter = substringFilter

	pd := list.NewDefaultDelegate()
	pd.ShowDescription = false
	pd.SetSpacing(0)
	pd.SetHeight(1)
	p := list.New(nil, pd, 0, 0)
	p.Filter = substringFilter
	p.SetShowTitle(false)
	p.SetShowHelp(false)
	p.DisableQuitKeybindings()

	ti := textinput.New()
	ti.Prompt = "› "

	return &model{s: s, list: l, pick: p, input: ti, loading: true}
}

func tick() tea.Cmd {
	return tea.Tick(3*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *model) Init() tea.Cmd { return tea.Batch(m.fetch(), tick()) }

func (m *model) fetch() tea.Cmd {
	s, ki := m.s, m.kind
	return func() tea.Msg {
		its, err := s.items(kinds[ki])
		return itemsMsg{s: s, k: ki, items: its, err: err}
	}
}

func (m *model) setStatus(text string, isErr bool) { m.status, m.statusErr = text, isErr }

func (m *model) shutdown() {
	m.closeLogs()
	m.closeMulti()
	for _, f := range m.fwds {
		f.cancel()
	}
}

func (m *model) closeLogs() {
	if m.logs != nil && m.logs.st != nil {
		m.logs.st.cancel()
	}
	m.logs = nil
}

func (m *model) selected() (item, bool) {
	it, ok := m.list.SelectedItem().(item)
	return it, ok
}

func (m *model) setKind(i int) tea.Cmd {
	m.kind = (i + len(kinds)) % len(kinds)
	m.list.ResetFilter()
	m.list.SetItems(nil)
	m.loading = true
	return m.fetch()
}

func (m *model) resize() {
	m.list.SetSize(m.w, max(m.h-chromeHeight, 3))
	m.pick.SetSize(m.w, max(m.h-3, 3))
	m.vp.Width, m.vp.Height = m.w, max(m.h-2, 3)
	m.input.Width = max(m.w-len(m.inputLabel)-8, 10)
	if m.multi != nil {
		m.multi.refresh(m.w, m.h)
	}
	if m.logs != nil {
		m.logs.vp.Width, m.logs.vp.Height = m.w, max(m.h-2, 3)
		m.logs.refresh(m.w)
	}
}

// ---- update ----

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.resize()
		return m, nil

	case itemsMsg:
		if msg.s != m.s || msg.k != m.kind {
			return m, nil // stale response from before a context/ns/kind switch
		}
		m.loading = false
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		unfiltered := m.list.FilterState() == list.Unfiltered
		sel := ""
		if it, ok := m.selected(); ok {
			sel = it.name
		}
		rows := make([]list.Item, len(msg.items))
		for i, it := range msg.items {
			rows[i] = it
		}
		cmd := m.list.SetItems(rows)
		if unfiltered && sel != "" {
			for i, it := range msg.items {
				if it.name == sel {
					m.list.Select(i)
					break
				}
			}
		}
		return m, cmd

	case tickMsg:
		next := tick()
		if (m.mode == modeBrowse || m.mode == modeInput || m.mode == modeConfirm) &&
			m.list.FilterState() == list.Unfiltered {
			return m, tea.Batch(m.fetch(), next)
		}
		return m, next

	case doneMsg:
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
		} else if msg.text != "" {
			m.setStatus(msg.text, false)
		}
		if msg.refresh {
			return m, m.fetch()
		}
		return m, nil

	case textMsg:
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		m.vp = viewport.New(m.w, max(m.h-2, 3))
		m.vp.SetContent(clean(msg.body))
		m.vpTitle = msg.title
		m.mode = modeText
		return m, nil

	case secretMsg:
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		m.sec = &secretView{name: msg.name, keys: msg.keys, vals: msg.vals, shown: map[string]bool{}}
		m.mode = modeSecret
		return m, nil

	case pickMsg:
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		rows := make([]list.Item, len(msg.items))
		for i, s := range msg.items {
			rows[i] = strItem(s)
		}
		m.pick.ResetFilter()
		m.pick.SetItems(rows)
		m.pickWhat = msg.what
		m.mode = modePick
		return m, nil

	case logMsg:
		lv := msg.lv
		if m.logs != lv || lv.st != msg.st {
			return m, nil // stream was replaced or closed
		}
		for _, l := range msg.lines {
			lv.lines = append(lv.lines, clean(l))
		}
		if n := len(lv.lines); n > maxLogLines {
			lv.lines = lv.lines[n-maxLogLines:]
		}
		lv.refresh(m.w)
		if msg.closed {
			return m, nil
		}
		return m, waitLog(lv, lv.st)

	case fwdMsg:
		return m, nil

	case canCreateMsg:
		if msg.err != nil {
			m.setStatus("permission check failed: "+msg.err.Error(), true)
			return m, nil
		}
		if !msg.ok {
			m.setStatus(fmt.Sprintf("you are not allowed to create secrets in %s/%s", m.s.ctx, m.s.ns), true)
			return m, nil
		}
		return m, m.promptSecretName()

	case linksMsg:
		m.setStatus("", false)
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		m.links = &linkView{title: msg.title, items: msg.links}
		if first, _ := m.links.unresolved(); first >= 0 {
			m.links.cur = first
		}
		m.mode = modeLinks
		return m, tea.EnableMouseCellMotion

	case mlogMsg:
		mv := msg.mv
		if m.multi != mv || mv.svcs[msg.idx].st != msg.st {
			return m, nil
		}
		for _, l := range msg.lines {
			mv.add(msg.idx, l)
		}
		mv.refresh(m.w, m.h)
		if msg.closed {
			return m, nil
		}
		return m, waitMulti(mv, msg.idx, msg.st)

	case tea.MouseMsg:
		if m.mode == modeLinks && msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			m.linkClick(msg.Y)
		}
		return m, nil

	case fwdSvcMsg:
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		if len(msg.svcs) == 1 {
			return m, m.forwardPrompt(msg.svcs[0])
		}
		m.fwdSvcs = msg.svcs
		names := make([]string, len(msg.svcs))
		for i, sv := range msg.svcs {
			names[i] = sv.name
		}
		return m, func() tea.Msg { return pickMsg{what: "service to forward", items: names} }

	case envTargetMsg:
		if msg.s != m.s || m.mode != modeBrowse {
			return m, nil
		}
		m.setStatus("", false)
		m.envTgt = msg.target
		names := make([]string, 0, len(msg.target.podSpec.Containers)+1)
		for _, c := range msg.target.podSpec.Containers {
			names = append(names, c.Name)
		}
		names = append(names, allContainersOption)
		return m, func() tea.Msg { return pickMsg{what: "container for .env", items: names} }

	case envReadyMsg:
		if msg.s != m.s || m.mode != modeBrowse {
			return m, nil
		}
		m.envTgt = nil
		m.setStatus("", false)
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		if len(msg.result.entries) == 0 {
			if len(msg.result.warnings) > 0 {
				m.setStatus("could not resolve env vars: "+msg.result.warnings[0], true)
			} else {
				m.setStatus(msg.result.source+" has no env vars in spec", false)
			}
			return m, nil
		}
		return m, m.promptEnvFile(msg.result)

	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			m.shutdown()
			return m, tea.Quit
		}
		return m, m.handleKey(msg)
	}

	// Anything else (e.g. the list's async filter results) belongs to the
	// list currently on screen.
	var cmd tea.Cmd
	if m.mode == modePick {
		m.pick, cmd = m.pick.Update(msg)
	} else {
		m.list, cmd = m.list.Update(msg)
	}
	return m, cmd
}

func (m *model) handleKey(k tea.KeyMsg) tea.Cmd {
	switch m.mode {
	case modeBrowse:
		return m.browseKey(k)
	case modePick:
		return m.pickKey(k)
	case modeInput:
		switch k.String() {
		case "esc":
			m.mode = modeBrowse
			return nil
		case "enter":
			v, fn := strings.TrimSpace(m.input.Value()), m.inputFn
			m.mode = modeBrowse
			return fn(v)
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return cmd
	case modeConfirm:
		fn := m.confirmFn
		m.mode = modeBrowse
		if k.String() == "y" || k.String() == "Y" {
			return fn()
		}
		m.setStatus("cancelled", false)
		return nil
	case modeText:
		switch k.String() {
		case "esc", "q":
			m.mode = modeBrowse
			return nil
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(k)
		return cmd
	case modeSecret:
		return m.secretKey(k)
	case modeLogs:
		return m.logKey(k)
	case modeForwards:
		return m.fwdKey(k)
	case modeLinks:
		return m.linkKey(k)
	case modeMulti:
		return m.multiKey(k)
	}
	return nil
}

func (m *model) browseKey(k tea.KeyMsg) tea.Cmd {
	if m.list.FilterState() == list.Filtering {
		return m.delegateList(k)
	}
	m.setStatus("", false)
	cur := kinds[m.kind]
	key := k.String()

	switch key {
	case "q":
		m.shutdown()
		return tea.Quit
	case "tab":
		return m.setKind(m.kind + 1)
	case "shift+tab":
		return m.setKind(m.kind - 1)
	case "1", "2", "3", "4", "5":
		n, _ := strconv.Atoi(key)
		return m.setKind(n - 1)
	case "R":
		return m.fetch()
	case "n":
		s := m.s
		return func() tea.Msg {
			ns, err := s.namespaces()
			return pickMsg{"namespace", ns, err}
		}
	case "c":
		return func() tea.Msg {
			cs, err := contexts()
			return pickMsg{"context", cs, err}
		}
	case "p":
		m.mode = modeForwards
		return nil
	case "N":
		if cur.res != "secret" {
			return nil
		}
		s := m.s
		m.setStatus("checking permissions…", false)
		return func() tea.Msg {
			ok, err := s.canCreateSecrets()
			return canCreateMsg{ok, err}
		}
	}

	it, ok := m.selected()
	if !ok {
		return m.delegateList(k)
	}
	s := m.s

	switch key {
	case "enter", "d":
		if cur.res == "secret" && key == "enter" {
			return func() tea.Msg {
				ks, vs, err := s.secretData(it.name)
				return secretMsg{it.name, ks, vs, err}
			}
		}
		return func() tea.Msg {
			o, err := s.out("describe", target(cur, it))
			return textMsg{"describe " + target(cur, it), o, err}
		}
	case "l":
		if cur.res == "secret" {
			return nil
		}
		return m.openLogs(cur, it)
	case "L":
		if cur.res == "secret" {
			return nil
		}
		m.setStatus("detecting linked services…", false)
		return func() tea.Msg {
			ls, err := s.links(cur, it)
			return linksMsg{title: target(cur, it), links: ls, err: err}
		}
	case "r":
		if !cur.workload() {
			return nil
		}
		return m.confirm(fmt.Sprintf("Restart %s in %s/%s?", target(cur, it), s.ctx, s.ns), func() tea.Cmd {
			return func() tea.Msg {
				_, err := s.out("rollout", "restart", target(cur, it))
				return doneMsg{text: "restarting " + target(cur, it), err: err, refresh: true}
			}
		})
	case "D":
		if cur.res != "pod" {
			return nil
		}
		return m.confirm(fmt.Sprintf("Delete pod %s in %s/%s?", it.name, s.ctx, s.ns), func() tea.Cmd {
			return func() tea.Msg {
				_, err := s.out("delete", "pod", it.name, "--wait=false")
				return doneMsg{text: "deleted pod " + it.name, err: err, refresh: true}
			}
		})
	case "s":
		if !cur.workload() {
			return nil
		}
		return m.prompt("Scale "+target(cur, it)+" to replicas", "", func(v string) tea.Cmd {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				m.setStatus("replicas must be a non-negative number", true)
				return nil
			}
			return func() tea.Msg {
				_, err := s.out("scale", target(cur, it), "--replicas="+v)
				return doneMsg{text: fmt.Sprintf("scaled %s to %d", target(cur, it), n), err: err, refresh: true}
			}
		})
	case "f":
		if cur.res == "secret" {
			return nil
		}
		return m.openForward(cur, it)
	case "e":
		if cur.res == "secret" {
			return nil
		}
		return m.startEnvExport(cur, it)
	case "x":
		if cur.res != "pod" && !cur.workload() {
			return nil
		}
		c := s.cmd(context.Background(), "exec", "-it", target(cur, it), "--",
			"sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash || exec sh")
		return tea.ExecProcess(c, func(err error) tea.Msg {
			return doneMsg{text: "shell closed", err: err}
		})
	}
	return m.delegateList(k)
}

func (m *model) delegateList(k tea.KeyMsg) tea.Cmd {
	var cmd tea.Cmd
	m.list, cmd = m.list.Update(k)
	return cmd
}

func (m *model) confirm(msg string, fn func() tea.Cmd) tea.Cmd {
	m.confirmMsg, m.confirmFn, m.mode = msg, fn, modeConfirm
	return nil
}

func (m *model) prompt(label, def string, fn func(string) tea.Cmd) tea.Cmd {
	m.input.EchoMode = textinput.EchoNormal
	m.inputLabel, m.inputFn, m.mode = label, fn, modeInput
	m.input.SetValue(def)
	m.input.CursorEnd()
	m.input.Width = max(m.w-len(label)-8, 10)
	return tea.Batch(m.input.Focus(), textinput.Blink)
}

func (m *model) pickKey(k tea.KeyMsg) tea.Cmd {
	if m.pick.FilterState() != list.Filtering {
		switch k.String() {
		case "esc":
			if m.pick.FilterState() == list.Unfiltered {
				m.mode = modeBrowse
				m.envTgt = nil
				return nil
			}
		case "q":
			m.mode = modeBrowse
			m.envTgt = nil
			return nil
		case "enter":
			v, ok := m.pick.SelectedItem().(strItem)
			m.mode = modeBrowse
			if !ok {
				return nil
			}
			return m.applyPick(string(v))
		}
	}
	var cmd tea.Cmd
	m.pick, cmd = m.pick.Update(k)
	return cmd
}

func (m *model) applyPick(v string) tea.Cmd {
	switch m.pickWhat {
	case "container for .env":
		tgt := m.envTgt
		m.envTgt = nil
		if tgt == nil {
			return nil
		}
		idx := -1
		if v != allContainersOption {
			for i, c := range tgt.podSpec.Containers {
				if c.Name == v {
					idx = i
					break
				}
			}
		}
		s := m.s
		m.setStatus("resolving env vars…", false)
		return func() tea.Msg {
			return envReadyMsg{s: s, result: s.resolveEnv(tgt, idx)}
		}
	case "service to forward":
		for _, sv := range m.fwdSvcs {
			if sv.name == v {
				return m.forwardPrompt(sv)
			}
		}
		return nil
	case "namespace":
		m.s.ns = v
	case "context":
		m.s.ctx = v
		m.s.ns = contextNamespace(v)
	}
	m.list.ResetFilter()
	m.list.SetItems(nil)
	m.loading = true
	m.setStatus(fmt.Sprintf("switched to %s/%s", m.s.ctx, m.s.ns), false)
	return m.fetch()
}

// ---- secrets ----

func (m *model) secretKey(k tea.KeyMsg) tea.Cmd {
	sv := m.sec
	if len(sv.keys) == 0 {
		m.mode = modeBrowse
		return nil
	}
	key := sv.keys[sv.cur]
	switch k.String() {
	case "esc", "q":
		m.mode, m.sec = modeBrowse, nil
	case "up", "k":
		sv.cur = max(sv.cur-1, 0)
	case "down", "j":
		sv.cur = min(sv.cur+1, len(sv.keys)-1)
	case "enter", " ":
		sv.shown[key] = !sv.shown[key]
	case "a":
		all := true
		for _, kk := range sv.keys {
			all = all && sv.shown[kk]
		}
		for _, kk := range sv.keys {
			sv.shown[kk] = !all
		}
	case "c":
		if err := clipboard(sv.vals[key]); err != nil {
			m.setStatus("copy failed: "+err.Error(), true)
		} else {
			m.setStatus("copied "+key+" to clipboard", false)
		}
	}
	return nil
}

func clipboard(b []byte) error {
	c := exec.Command("pbcopy")
	c.Stdin = strings.NewReader(string(b))
	return c.Run()
}

// ---- logs ----

func waitLog(lv *logView, st *logStream) tea.Cmd {
	return func() tea.Msg {
		line, ok := <-st.ch
		if !ok {
			return logMsg{lv: lv, st: st, closed: true}
		}
		lines := []string{line}
		for len(lines) < 500 { // batch bursts into one re-render
			select {
			case l, ok := <-st.ch:
				if !ok {
					return logMsg{lv: lv, st: st, lines: lines, closed: true}
				}
				lines = append(lines, l)
			default:
				return logMsg{lv: lv, st: st, lines: lines}
			}
		}
		return logMsg{lv: lv, st: st, lines: lines}
	}
}

func (m *model) openLogs(k kind, it item) tea.Cmd {
	lv := &logView{title: target(k, it), k: k, it: it, follow: true, wrap: true}
	lv.vp = viewport.New(m.w, max(m.h-2, 3))
	m.logs = lv
	if cmd := m.startLogs(); cmd != nil {
		m.mode = modeLogs
		return cmd
	}
	m.logs = nil
	return nil
}

func (m *model) startLogs() tea.Cmd {
	lv := m.logs
	if lv.st != nil {
		lv.st.cancel()
	}
	lv.lines = nil
	lv.follow = true
	if lv.k.res == "pod" {
		args, err := logArgs(lv.k, lv.it, sinceOpts[lv.since])
		if err != nil {
			m.setStatus(err.Error(), true)
			return nil
		}
		lv.st = m.s.stream(args)
	} else {
		if lv.it.selector == "" {
			m.setStatus(lv.it.name+" has no label selector, can't find its pods", true)
			return nil
		}
		// one stream per pod, picking up replicas created after we started
		lv.st = m.s.follow(lv.it.selector, sinceOpts[lv.since], 500, false, true)
	}
	lv.refresh(m.w)
	return waitLog(lv, lv.st)
}

func (m *model) logKey(k tea.KeyMsg) tea.Cmd {
	lv := m.logs
	switch k.String() {
	case "esc", "q":
		m.closeLogs()
		m.mode = modeBrowse
		return nil
	case "f":
		lv.follow = !lv.follow
		if lv.follow {
			lv.vp.GotoBottom()
		}
		return nil
	case "w":
		lv.wrap = !lv.wrap
		lv.refresh(m.w)
		return nil
	case "c":
		lv.lines = nil
		lv.refresh(m.w)
		return nil
	case "t":
		lv.since = (lv.since + 1) % len(sinceOpts)
		return m.startLogs()
	case "g":
		lv.follow = false
		lv.vp.GotoTop()
		return nil
	case "G":
		lv.follow = true
		lv.vp.GotoBottom()
		return nil
	}
	var cmd tea.Cmd
	lv.vp, cmd = lv.vp.Update(k)
	lv.follow = lv.vp.AtBottom() // scrolling up pauses follow, reaching the end resumes it
	return cmd
}

// ---- port-forward ----

var portRe = regexp.MustCompile(`^\d{1,5}(:\d{1,5})?$`)

func (m *model) openForward(k kind, it item) tea.Cmd {
	if k.res == "svc" {
		return m.forwardPrompt(it)
	}
	s := m.s
	return func() tea.Msg {
		svcs, err := s.servicesFor(it.labels)
		if err == nil && len(svcs) == 0 {
			err = fmt.Errorf("no service selects %s", it.name)
		}
		return fwdSvcMsg{svcs: svcs, err: err}
	}
}

// forwardPrompt asks for ports and forwards the given service.
func (m *model) forwardPrompt(svc item) tea.Cmd {
	def := ""
	if len(svc.ports) > 0 {
		r := svc.ports[0]
		l := r
		if l < 1024 {
			l += 8000
		}
		def = fmt.Sprintf("%d:%d", l, r)
	}
	tgt := "svc/" + svc.name
	s := m.s
	return m.prompt("Forward "+tgt+" (local:remote)", def, func(v string) tea.Cmd {
		if !portRe.MatchString(v) {
			m.setStatus("expected PORT or LOCAL:REMOTE", true)
			return nil
		}
		f, err := startForward(s, tgt, v)
		if err != nil {
			m.setStatus(err.Error(), true)
			return nil
		}
		m.fwds = append(m.fwds, f)
		m.setStatus(fmt.Sprintf("forwarding localhost:%s → %s  (p to manage)", strings.Split(v, ":")[0], tgt), false)
		return nil
	})
}

func startForward(s scope, tgt, ports string) (*forward, error) {
	local := strings.Split(ports, ":")[0]
	ln, err := net.Listen("tcp", "127.0.0.1:"+local)
	if err != nil {
		return nil, fmt.Errorf("local port %s is not available", local)
	}
	ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	f := &forward{target: tgt, ports: ports, cancel: cancel, last: "starting…"}
	pr, pw := io.Pipe()
	cmd := s.cmd(ctx, "port-forward", tgt, ports)
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		pw.Close()
		f.mu.Lock()
		f.done = true
		if err != nil && ctx.Err() == nil && !strings.Contains(f.last, "error") {
			f.last = "exited: " + err.Error()
		}
		f.mu.Unlock()
		prog.Send(fwdMsg{})
	}()
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			f.mu.Lock()
			f.last = clean(sc.Text())
			f.mu.Unlock()
			prog.Send(fwdMsg{})
		}
	}()
	return f, nil
}

func (m *model) fwdKey(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "esc", "q", "p":
		m.mode = modeBrowse
	case "up", "k":
		m.fwdCur = max(m.fwdCur-1, 0)
	case "down", "j":
		m.fwdCur = max(min(m.fwdCur+1, len(m.fwds)-1), 0) // never below 0, even with no forwards
	case "x", "d", "delete":
		if m.fwdCur >= 0 && m.fwdCur < len(m.fwds) {
			m.fwds[m.fwdCur].cancel()
			m.fwds = append(m.fwds[:m.fwdCur], m.fwds[m.fwdCur+1:]...)
			m.fwdCur = max(min(m.fwdCur, len(m.fwds)-1), 0)
		}
	}
	return nil
}

// ---- text helpers ----

// clean strips terminal escape sequences from remote-controlled text (logs,
// secrets, describe output) so a pod can't drive our terminal, and normalises
// whitespace that would break layout.
func clean(s string) string {
	s = ansi.Strip(s)
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func preview(b []byte, width int) string {
	if !utf8.Valid(b) {
		return dim.Render(fmt.Sprintf("<binary, %d bytes>", len(b)))
	}
	s := strings.ReplaceAll(clean(string(b)), "\n", "⏎")
	return ansi.Truncate(s, width, "…")
}

// ---- view ----

func (m *model) View() string {
	if m.w == 0 {
		return ""
	}
	switch m.mode {
	case modePick:
		return m.viewPick()
	case modeText:
		return m.title(m.vpTitle) + "\n" + m.vp.View() + "\n" +
			m.fit(dim.Render("↑/↓ scroll · esc back"))
	case modeSecret:
		return m.viewSecret()
	case modeLogs:
		return m.viewLogs()
	case modeForwards:
		return m.viewForwards()
	case modeLinks:
		return m.viewLinks()
	case modeMulti:
		return m.viewMulti()
	}
	return m.viewBrowse()
}

func (m *model) fit(s string) string { return ansi.Truncate(s, m.w, "…") }

func (m *model) title(t string) string {
	return m.fit(lipgloss.NewStyle().Bold(true).Foreground(accent).Render(" "+t)) + "\n"
}

func (m *model) header() string {
	line := lipgloss.NewStyle().Bold(true).Foreground(accent).Render(" kt ") +
		warn.Render("⎈ "+m.s.ctx) + dim.Render("  ns: ") + lipgloss.NewStyle().Bold(true).Render(m.s.ns)
	if n := m.liveForwards(); n > 0 {
		line += okStyle.Render(fmt.Sprintf("  ⇄ %d forwarding", n))
	}
	var tabs []string
	for i, k := range kinds {
		st := tabOff
		if i == m.kind {
			st = tabOn
		}
		tabs = append(tabs, st.Render(fmt.Sprintf("%d %s", i+1, k.label)))
	}
	return m.fit(line) + "\n" + m.fit(strings.Join(tabs, ""))
}

func (m *model) liveForwards() int {
	n := 0
	for _, f := range m.fwds {
		if _, done := f.snapshot(); !done {
			n++
		}
	}
	return n
}

func (m *model) viewBrowse() string {
	body := m.list.View()
	if m.loading {
		body = dim.Render("  loading…")
	} else if len(m.list.Items()) == 0 && m.list.FilterState() == list.Unfiltered {
		body = dim.Render("  nothing here")
	}
	body = lipgloss.NewStyle().Height(max(m.h-chromeHeight, 3)).MaxHeight(max(m.h-chromeHeight, 3)).Render(body)

	var l1 string
	switch m.mode {
	case modeInput:
		l1 = warn.Render(m.inputLabel) + " " + m.input.View()
	case modeConfirm:
		l1 = warn.Render(m.confirmMsg) + dim.Render("  y to confirm, any other key cancels")
	case modeBrowse:
		if m.status != "" {
			st := okStyle
			if m.statusErr {
				st = errStyle
			}
			l1 = st.Render(m.status)
		}
	}

	var keys string
	switch cur := kinds[m.kind]; {
	case cur.workload():
		keys = "enter describe · l logs · L linked logs · r restart · s scale · f forward · e .env · x shell"
	case cur.res == "pod":
		keys = "enter describe · l logs · L linked logs · D delete · f forward · e .env · x shell"
	case cur.res == "svc":
		keys = "enter describe · l logs · L linked logs · f forward · e .env"
	default:
		keys = "enter reveal values · d describe · N new secret"
	}
	common := "tab/1-5 kind · n namespace · c context · / search · p forwards · R refresh · q quit"
	return m.header() + "\n" + body + "\n" + m.fit(l1) + "\n" + m.fit(dim.Render(keys)) + "\n" + m.fit(dim.Render(common))
}

func (m *model) viewPick() string {
	return m.title("Select "+m.pickWhat) + m.pick.View() + "\n" +
		m.fit(dim.Render("/ search · enter select · esc cancel"))
}

func (m *model) viewSecret() string {
	sv := m.sec
	rows := max(m.h-4, 3)
	if sv.cur < sv.off {
		sv.off = sv.cur
	}
	if sv.cur >= sv.off+rows {
		sv.off = sv.cur - rows + 1
	}
	kw := 0
	for _, k := range sv.keys {
		kw = max(kw, lipgloss.Width(k))
	}
	kw = min(kw, m.w/2)

	var b strings.Builder
	end := min(sv.off+rows, len(sv.keys))
	for i := sv.off; i < end; i++ {
		k := sv.keys[i]
		val := dim.Render("••••••••")
		if sv.shown[k] {
			val = preview(sv.vals[k], max(m.w-kw-6, 10))
		}
		name := lipgloss.NewStyle().Width(kw).Render(ansi.Truncate(k, kw, "…"))
		line := "  " + name + "  " + val
		if i == sv.cur {
			line = selRow.Render("▌ "+name) + "  " + val
		}
		b.WriteString(m.fit(line) + "\n")
	}
	if len(sv.keys) == 0 {
		b.WriteString(dim.Render("  (secret has no data)") + "\n")
	}
	pad := rows - (end - sv.off)
	if len(sv.keys) == 0 {
		pad--
	}
	b.WriteString(strings.Repeat("\n", max(pad, 0)))

	status := ""
	if m.status != "" {
		st := okStyle
		if m.statusErr {
			st = errStyle
		}
		status = st.Render(m.status)
	}
	return m.title(fmt.Sprintf("secret/%s  ·  %s/%s", sv.name, m.s.ctx, m.s.ns)) +
		m.fit(dim.Render(fmt.Sprintf("  %d keys · values hidden until revealed", len(sv.keys)))) + "\n" +
		b.String() + m.fit(status) + "\n" +
		m.fit(dim.Render("enter reveal/hide · a all · c copy value · ↑/↓ move · esc back"))
}

func (m *model) viewLogs() string {
	lv := m.logs
	flags := fmt.Sprintf("since %s · follow %s · wrap %s", sinceOpts[lv.since], onOff(lv.follow), onOff(lv.wrap))
	return m.title("logs "+lv.title+"  "+dim.Render(flags)) + lv.vp.View() + "\n" +
		m.fit(dim.Render("f follow · w wrap · c clear · t since · g/G top/bottom · ↑/↓ scroll · esc back"))
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (m *model) viewForwards() string {
	var b strings.Builder
	for i, f := range m.fwds {
		last, done := f.snapshot()
		dot := okStyle.Render("●")
		if done {
			dot = errStyle.Render("✗")
		}
		cur := "  "
		if i == m.fwdCur {
			cur = selRow.Render("▌ ")
		}
		b.WriteString(m.fit(fmt.Sprintf("%s%s %s  %s  %s", cur, dot, f.target, f.ports, dim.Render(last))) + "\n")
	}
	if len(m.fwds) == 0 {
		b.WriteString(dim.Render("  no port-forwards. Press f on a pod, service or workload to start one.") + "\n")
	}
	return m.title("port-forwards") + b.String() +
		strings.Repeat("\n", max(m.h-len(m.fwds)-3, 0)) +
		m.fit(dim.Render("x stop · ↑/↓ move · esc back · forwards stop when kt quits"))
}

// ---- main ----

func main() {
	ns := flag.String("n", "", "namespace (default: from kube context)")
	ctx := flag.String("context", "", "kube context (default: current)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: kt [-n namespace] [--context name]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("kt", version)
		return
	}

	if _, err := exec.LookPath("kubectl"); err != nil {
		fatal("kubectl not found in PATH")
	}
	cur := *ctx
	if cur == "" {
		var err error
		if cur, err = plain("config", "current-context"); err != nil || cur == "" {
			fatal("no current kube context; pass --context")
		}
	}
	n := *ns
	if n == "" {
		n = contextNamespace(cur)
	}

	m := newModel(scope{ctx: cur, ns: n})
	prog = tea.NewProgram(m, tea.WithAltScreen())
	if _, err := prog.Run(); err != nil {
		m.shutdown()
		fatal(err.Error())
	}
	m.shutdown()
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "kt:", msg)
	os.Exit(1)
}

// substringFilter matches when every space-separated term appears (case-
// insensitively) somewhere in the target. Items put their name first, so
// highlights are only reported for hits inside the name.
func substringFilter(term string, targets []string) []list.Rank {
	terms := strings.Fields(strings.ToLower(term))
	var out []list.Rank
	for i, t := range targets {
		lt := strings.ToLower(t)
		name := lt
		if j := strings.IndexByte(lt, ' '); j >= 0 {
			name = lt[:j]
		}
		var idx []int
		ok := true
		for _, w := range terms {
			p := strings.Index(lt, w)
			if p < 0 {
				ok = false
				break
			}
			if p+len(w) <= len(name) {
				for r := p; r < p+len(w); r++ {
					idx = append(idx, r)
				}
			}
		}
		if ok {
			out = append(out, list.Rank{Index: i, MatchedIndexes: idx})
		}
	}
	return out
}

// ---- new secret ----

type newSecret struct {
	name string
	keys []string
	data map[string][]byte
}

var (
	secretNameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	secretKeyRe  = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)
)

func (m *model) promptSecretName() tea.Cmd {
	return m.prompt("New secret name", "", func(v string) tea.Cmd {
		if v == "" {
			m.setStatus("cancelled", false)
			return nil
		}
		if len(v) > 253 || !secretNameRe.MatchString(v) {
			m.setStatus("name must be lowercase letters, digits, '-' or '.'", true)
			return nil
		}
		return m.promptSecretKey(&newSecret{name: v, data: map[string][]byte{}})
	})
}

func (m *model) promptSecretKey(ns *newSecret) tea.Cmd {
	label := fmt.Sprintf("%s · key #%d (empty to finish)", ns.name, len(ns.keys)+1)
	return m.prompt(label, "", func(v string) tea.Cmd {
		if v == "" {
			if len(ns.keys) == 0 {
				m.setStatus("cancelled: no keys added", false)
				return nil
			}
			s := m.s
			return m.confirm(fmt.Sprintf("Create secret %s (%d keys) in %s/%s?", ns.name, len(ns.keys), s.ctx, s.ns), func() tea.Cmd {
				return func() tea.Msg {
					err := s.createSecret(ns.name, ns.data)
					return doneMsg{text: "created secret " + ns.name, err: err, refresh: true}
				}
			})
		}
		if !secretKeyRe.MatchString(v) {
			m.setStatus("key may only contain letters, digits, '-', '_' and '.'", true)
			return m.promptSecretKey(ns)
		}
		if _, dup := ns.data[v]; dup {
			m.setStatus("key "+v+" already added", true)
			return m.promptSecretKey(ns)
		}
		return m.promptSecretValue(ns, v)
	})
}

func (m *model) promptSecretValue(ns *newSecret, key string) tea.Cmd {
	cmd := m.prompt(fmt.Sprintf("%s · value for %s (@/path loads a file)", ns.name, key), "", func(v string) tea.Cmd {
		val := []byte(v)
		if strings.HasPrefix(v, "@") {
			b, err := os.ReadFile(expandHome(v[1:]))
			if err != nil {
				m.setStatus(err.Error(), true)
				return m.promptSecretKey(ns)
			}
			val = b
		}
		ns.keys = append(ns.keys, key)
		ns.data[key] = val
		return m.promptSecretKey(ns)
	})
	m.input.EchoMode = textinput.EchoPassword
	m.input.EchoCharacter = '•'
	return cmd
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return h + p[1:]
		}
	}
	return p
}

// ---- .env export ----

func (m *model) startEnvExport(k kind, it item) tea.Cmd {
	s := m.s
	m.setStatus("fetching env vars…", false)
	return func() tea.Msg {
		tgt, err := s.fetchEnvTarget(k, it)
		if err != nil {
			return envReadyMsg{s: s, err: err}
		}
		if len(tgt.podSpec.Containers) > 1 {
			return envTargetMsg{s: s, target: tgt}
		}
		return envReadyMsg{s: s, result: s.resolveEnv(tgt, 0)}
	}
}

func (m *model) promptEnvFile(res *envResult) tea.Cmd {
	label := fmt.Sprintf("Export %d env vars to", len(res.entries))
	if len(res.warnings) > 0 {
		label = fmt.Sprintf("Export %d env vars (%d unresolved) to", len(res.entries), len(res.warnings))
	}
	def := "./" + res.itemName + ".env"
	return m.prompt(label, def, func(v string) tea.Cmd {
		if v == "" {
			m.setStatus("cancelled", false)
			return nil
		}
		path := expandHome(v)
		if info, err := os.Stat(path); err == nil {
			if info.IsDir() {
				m.setStatus(path+" is a directory", true)
				return nil
			}
			return m.confirm(fmt.Sprintf("Overwrite %s?", path), func() tea.Cmd {
				return writeEnvCmd(path, res)
			})
		} else if !os.IsNotExist(err) {
			m.setStatus(err.Error(), true)
			return nil
		}
		return writeEnvCmd(path, res)
	})
}

func writeEnvCmd(path string, res *envResult) tea.Cmd {
	return func() tea.Msg {
		if err := writeDotEnv(path, res); err != nil {
			return doneMsg{err: err}
		}
		msg := fmt.Sprintf("wrote %d env vars to %s", len(res.entries), path)
		if len(res.warnings) > 0 {
			msg += fmt.Sprintf(" (%d unresolved — see comments)", len(res.warnings))
		}
		return doneMsg{text: msg}
	}
}
