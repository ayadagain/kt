package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// ---- link checklist ----

type linkView struct {
	title   string
	items   []link
	cur     int
	off     int
	rowItem []int // item index per on-screen row from the last render (-1 = header), for mouse clicks
}

// choose toggles a link; for "pick one" groups it selects this one and
// clears its alternatives.
func (lv *linkView) choose(i int) {
	it := &lv.items[i]
	switch {
	case it.dir == "self":
	case it.group != "":
		for j := range lv.items {
			if lv.items[j].group == it.group {
				lv.items[j].on = j == i
			}
		}
	default:
		it.on = !it.on
	}
}

// unresolved returns the first "pick one" item whose group has no choice yet.
func (lv *linkView) unresolved() (int, int) {
	picked := map[string]bool{}
	for _, it := range lv.items {
		if it.group != "" && it.on {
			picked[it.group] = true
		}
	}
	first, groups, seen := -1, 0, map[string]bool{}
	for i, it := range lv.items {
		if it.group != "" && !picked[it.group] && !seen[it.group] {
			seen[it.group] = true
			groups++
			if first < 0 {
				first = i
			}
		}
	}
	return first, groups
}

func (m *model) linkClick(y int) {
	lv := m.links
	if i := y - 2; i >= 0 && i < len(lv.rowItem) && lv.rowItem[i] >= 0 {
		lv.cur = lv.rowItem[i]
		lv.choose(lv.cur)
	}
}

func (m *model) linkKey(k tea.KeyMsg) tea.Cmd {
	lv := m.links
	switch k.String() {
	case "esc", "q":
		m.mode, m.links = modeBrowse, nil
		return tea.DisableMouse
	case "up", "k":
		lv.cur = max(lv.cur-1, 0)
	case "down", "j":
		lv.cur = min(lv.cur+1, len(lv.items)-1)
	case " ", "x":
		lv.choose(lv.cur)
	case "a": // all / none, for the plain checkboxes only; "pick one" groups stay as chosen
		all := true
		for _, it := range lv.items {
			all = all && (it.on || it.group != "")
		}
		for i := range lv.items {
			if lv.items[i].dir != "self" && lv.items[i].group == "" {
				lv.items[i].on = !all
			}
		}
	case "enter":
		if first, n := lv.unresolved(); first >= 0 {
			lv.cur = first
			m.setStatus(fmt.Sprintf("pick one for %d choice(s) first: %s", n, lv.items[first].ev), true)
			return nil
		}
		var sel []link
		for _, it := range lv.items {
			if it.on {
				sel = append(sel, it)
			}
		}
		title := lv.title
		m.links = nil
		m.setStatus("", false)
		return tea.Batch(tea.DisableMouse, m.startMulti(title, sel))
	}
	return nil
}

func (m *model) viewLinks() string {
	lv := m.links
	rows := max(m.h-5, 3)
	// visible window over items; group headers are drawn inline, so count them
	type row struct {
		text string
		item int
	}
	var all []row
	last := ""
	for i, it := range lv.items {
		if it.dir != last {
			last = it.dir
			h := map[string]string{
				"self": "Selected",
				"up":   "Callers (they call this service)",
				"down": "Dependencies (this service calls them)",
			}[it.dir]
			all = append(all, row{text: dim.Render("  " + h), item: -1})
		}
		box := "[ ]"
		if it.group != "" {
			box = "( )"
		}
		if it.on {
			box = okStyle.Render("[x]")
			if it.group != "" {
				box = okStyle.Render("(•)")
			}
		}
		tag := ""
		switch it.kind {
		case "amb":
			tag = warn.Render(" pick one")
		case "exact":
			tag = okStyle.Render(" exact")
		case "inferred":
			tag = dim.Render(" inferred")
		}
		name := svcColors[i%len(svcColors)].Render(it.name)
		line := "  " + box + " " + name + tag
		if it.ev != "" {
			line += dim.Render("  " + it.ev)
		}
		if i == lv.cur {
			line = selRow.Render("▌") + line[1:]
		}
		all = append(all, row{text: line, item: i})
	}
	curRow := 0
	for i, r := range all {
		if r.item == lv.cur {
			curRow = i
		}
	}
	if curRow < lv.off {
		lv.off = curRow
	}
	if curRow >= lv.off+rows {
		lv.off = curRow - rows + 1
	}
	end := min(lv.off+rows, len(all))
	var b strings.Builder
	lv.rowItem = lv.rowItem[:0]
	for _, r := range all[lv.off:end] {
		b.WriteString(m.fit(r.text) + "\n")
		lv.rowItem = append(lv.rowItem, r.item)
	}
	b.WriteString(strings.Repeat("\n", max(rows-(end-lv.off), 0)))
	n := 0
	for _, it := range lv.items {
		if it.on {
			n++
		}
	}
	sub := dim.Render(fmt.Sprintf("  %d selected · links come from env vars; \"inferred\" ones are guessed from the variable name", n))
	if _, g := lv.unresolved(); g > 0 {
		sub = warn.Render(fmt.Sprintf("  %d choice(s) need a pick: click or press space on the right service", g))
	}
	foot := dim.Render("click/space select · a all/none · enter stream logs · esc back")
	if m.status != "" && m.statusErr {
		foot = errStyle.Render(m.status)
	}
	return m.title("Linked logs · "+lv.title) + m.fit(sub) + "\n" + b.String() + m.fit(foot)
}

// ---- merged / split log view ----

var svcColors = func() []lipgloss.Style {
	var s []lipgloss.Style
	for _, c := range []string{"75", "215", "79", "211", "141", "185", "80", "203"} {
		s = append(s, lipgloss.NewStyle().Foreground(lipgloss.Color(c)))
	}
	return s
}()

type svcStream struct {
	name, sel string
	st        *logStream
	style     lipgloss.Style
}

type mlog struct {
	ts   time.Time
	svc  int
	text string
}

type multiView struct {
	title   string
	svcs    []*svcStream
	lines   []mlog
	solo    int // -1 = all services
	split   bool
	paneOff int
	vp      viewport.Model
	vps     map[int]*viewport.Model
	follow  bool
	wrap    bool
	since   int
	w, h    int // last known screen size, for grid layout
}

const (
	minPaneW = 40 // narrowest a pane may get before we add rows instead of columns
	minPaneH = 5  // header + 4 log lines
)

// grid picks a rows x cols layout for n panes that keeps every pane readable.
// cap is how many fit on one page; the rest are reached with [ and ].
func grid(n, w, body int) (cols, rows, cap int) {
	if n < 1 {
		return 1, 1, 1
	}
	cols = min(max(w/minPaneW, 1), n)
	rows = (n + cols - 1) / cols
	if maxRows := max(body/minPaneH, 1); rows > maxRows {
		rows = maxRows
	}
	cols = min((n+rows-1)/rows, max(w/minPaneW, 1)) // rebalance: fewer, wider columns when rows allow
	if cols*rows < n && cols < max(w/minPaneW, 1) {
		cols = min(cols+1, max(w/minPaneW, 1))
	}
	return cols, rows, cols * rows
}

type mlogMsg struct {
	mv     *multiView
	idx    int
	st     *logStream
	lines  []string
	closed bool
}

func waitMulti(mv *multiView, idx int, st *logStream) tea.Cmd {
	return func() tea.Msg {
		line, ok := <-st.ch
		if !ok {
			return mlogMsg{mv: mv, idx: idx, st: st, closed: true}
		}
		lines := []string{line}
		for len(lines) < 500 {
			select {
			case l, ok := <-st.ch:
				if !ok {
					return mlogMsg{mv: mv, idx: idx, st: st, lines: lines, closed: true}
				}
				lines = append(lines, l)
			default:
				return mlogMsg{mv: mv, idx: idx, st: st, lines: lines}
			}
		}
		return mlogMsg{mv: mv, idx: idx, st: st, lines: lines}
	}
}

func (m *model) startMulti(title string, sel []link) tea.Cmd {
	mv := &multiView{title: title, solo: -1, follow: true, wrap: true, vps: map[int]*viewport.Model{}}
	skipped := 0
	for _, l := range sel {
		if l.selector == "" {
			skipped++
			continue
		}
		mv.svcs = append(mv.svcs, &svcStream{name: l.name, sel: l.selector, style: svcColors[len(mv.svcs)%len(svcColors)]})
	}
	if len(mv.svcs) == 0 {
		m.mode = modeBrowse
		m.setStatus("nothing to stream: no selected service has a label selector", true)
		return nil
	}
	if skipped > 0 {
		m.setStatus(fmt.Sprintf("%d selected service(s) skipped: no label selector", skipped), true)
	}
	mv.vp = viewport.New(m.w, max(m.h-3, 3))
	m.multi = mv
	m.mode = modeMulti
	return m.startMultiStreams()
}

func (m *model) startMultiStreams() tea.Cmd {
	mv := m.multi
	var cmds []tea.Cmd
	for i, sv := range mv.svcs {
		if sv.st != nil {
			sv.st.cancel()
		}
		sv.st = m.s.follow(sv.sel, sinceOpts[mv.since], 300, true, false)
		cmds = append(cmds, waitMulti(mv, i, sv.st))
	}
	mv.lines = nil
	mv.follow = true
	mv.refresh(m.w, m.h)
	return tea.Batch(cmds...)
}

func (m *model) closeMulti() {
	if m.multi != nil {
		for _, sv := range m.multi.svcs {
			if sv.st != nil {
				sv.st.cancel()
			}
		}
	}
	m.multi = nil
}

// splitTS separates the RFC3339 timestamp `kubectl logs --timestamps` prepends.
func splitTS(line string) (time.Time, string, bool) {
	i := strings.IndexByte(line, ' ')
	if i < 20 {
		return time.Time{}, line, false
	}
	t, err := time.Parse(time.RFC3339Nano, line[:i])
	if err != nil {
		return time.Time{}, line, false
	}
	return t, line[i+1:], true
}

// add inserts a line in timestamp order. Streams arrive roughly sorted, so the
// scan from the end is short in practice.
func (mv *multiView) add(idx int, raw string) {
	raw = clean(raw)
	if raw == "" || strings.HasPrefix(raw, "Defaulted container") {
		return
	}
	ts, text, ok := splitTS(raw)
	if !ok {
		ts, text = time.Now(), raw
	}
	n := len(mv.lines)
	j := n
	for j > 0 && mv.lines[j-1].ts.After(ts) {
		j--
	}
	mv.lines = append(mv.lines, mlog{})
	copy(mv.lines[j+1:], mv.lines[j:n])
	mv.lines[j] = mlog{ts: ts, svc: idx, text: text}
	if len(mv.lines) > maxLogLines {
		mv.lines = mv.lines[len(mv.lines)-maxLogLines:]
	}
}

func (mv *multiView) visible() []int {
	if mv.solo >= 0 {
		return []int{mv.solo}
	}
	v := make([]int, len(mv.svcs))
	for i := range v {
		v[i] = i
	}
	return v
}

func (mv *multiView) paneSet(vis []int) []int {
	if mv.paneOff > len(vis)-1 {
		mv.paneOff = max(len(vis)-1, 0)
	}
	_, _, cp := grid(len(vis), mv.w, max(mv.h-3, 3)-0)
	return vis[mv.paneOff:min(mv.paneOff+cp, len(vis))]
}

func (mv *multiView) pane(i int) *viewport.Model {
	if mv.vps[i] == nil {
		v := viewport.New(0, 0)
		mv.vps[i] = &v
	}
	return mv.vps[i]
}

func fmtMsg(text string, width, indent int, wrap bool) string {
	if width < 10 {
		width = 10
	}
	if !wrap {
		return ansi.Truncate(text, width, "…")
	}
	return strings.ReplaceAll(ansi.Wrap(text, width, ""), "\n", "\n"+strings.Repeat(" ", indent))
}

func (mv *multiView) refresh(w, h int) {
	mv.w, mv.h = w, h
	body := max(h-3, 3)
	vis := mv.visible()
	if !mv.split {
		mv.vp.Width, mv.vp.Height = w, body
		mv.vp.SetContent(mv.renderMerged(w, vis))
		if mv.follow {
			mv.vp.GotoBottom()
		}
		return
	}
	panes := mv.paneSet(vis)
	if len(panes) == 0 {
		return
	}
	cols, rows, _ := grid(len(vis), w, body)
	pw := (w - (cols - 1)) / cols
	ph := max(body/rows-1, 2)
	for _, i := range panes {
		vp := mv.pane(i)
		vp.Width, vp.Height = pw, ph
		vp.SetContent(mv.renderPane(i, pw))
		if mv.follow {
			vp.GotoBottom()
		}
	}
}

const tsWidth = 12

func (mv *multiView) renderMerged(w int, vis []int) string {
	show := map[int]bool{}
	nameW := 0
	for _, i := range vis {
		show[i] = true
		nameW = max(nameW, lipgloss.Width(mv.svcs[i].name))
	}
	nameW = min(nameW, 24)
	prefix := tsWidth + 1 + nameW + 1
	var b strings.Builder
	first := true
	for _, l := range mv.lines {
		if !show[l.svc] {
			continue
		}
		if !first {
			b.WriteByte('\n')
		}
		first = false
		sv := mv.svcs[l.svc]
		name := ansi.Truncate(sv.name, nameW, "…")
		name += strings.Repeat(" ", nameW-lipgloss.Width(name))
		b.WriteString(dim.Render(l.ts.Local().Format("15:04:05.000")) + " " + sv.style.Render(name) + " " +
			fmtMsg(l.text, w-prefix, prefix, mv.wrap))
	}
	return b.String()
}

func (mv *multiView) renderPane(i, w int) string {
	var b strings.Builder
	first := true
	for _, l := range mv.lines {
		if l.svc != i {
			continue
		}
		if !first {
			b.WriteByte('\n')
		}
		first = false
		b.WriteString(dim.Render(l.ts.Local().Format("15:04:05.000")) + " " + fmtMsg(l.text, w-tsWidth-1, tsWidth+1, mv.wrap))
	}
	return b.String()
}

func (m *model) multiKey(k tea.KeyMsg) tea.Cmd {
	mv := m.multi
	n := len(mv.svcs)
	key := k.String()
	redraw := func() tea.Cmd { mv.refresh(m.w, m.h); return nil }
	switch key {
	case "esc", "q":
		m.closeMulti()
		m.mode = modeBrowse
		return nil
	case "m":
		mv.split = !mv.split
		mv.paneOff = 0
		return redraw()
	case "c":
		mv.lines = nil
		return redraw()
	case "f":
		mv.follow = !mv.follow
		return redraw()
	case "w":
		mv.wrap = !mv.wrap
		return redraw()
	case "t":
		mv.since = (mv.since + 1) % len(sinceOpts)
		return m.startMultiStreams()
	case "tab":
		mv.solo++
		if mv.solo >= n {
			mv.solo = -1
		}
		mv.paneOff = 0
		return redraw()
	case "shift+tab":
		mv.solo--
		if mv.solo < -1 {
			mv.solo = n - 1
		}
		mv.paneOff = 0
		return redraw()
	case "0":
		mv.solo, mv.paneOff = -1, 0
		return redraw()
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		if i := int(key[0] - '1'); i < n {
			if mv.solo == i {
				mv.solo = -1 // pressing the same number again returns to all
			} else {
				mv.solo = i
			}
			mv.paneOff = 0
		}
		return redraw()
	case "]":
		if _, _, cp := grid(len(mv.visible()), m.w, max(m.h-3, 3)); mv.split && mv.paneOff+cp < len(mv.visible()) {
			mv.paneOff += cp
		}
		return redraw()
	case "[":
		_, _, cp := grid(len(mv.visible()), m.w, max(m.h-3, 3))
		mv.paneOff = max(mv.paneOff-cp, 0)
		return redraw()
	case "g":
		mv.follow = false
		for _, vp := range mv.activeVPs() {
			vp.GotoTop()
		}
		return nil
	case "G":
		mv.follow = true
		for _, vp := range mv.activeVPs() {
			vp.GotoBottom()
		}
		return nil
	}
	var cmd tea.Cmd
	for _, vp := range mv.activeVPs() {
		*vp, cmd = vp.Update(k)
	}
	if vps := mv.activeVPs(); len(vps) > 0 {
		mv.follow = vps[0].AtBottom() // scrolling up pauses follow
	}
	return cmd
}

func (mv *multiView) activeVPs() []*viewport.Model {
	if !mv.split {
		return []*viewport.Model{&mv.vp}
	}
	var out []*viewport.Model
	for _, i := range mv.paneSet(mv.visible()) {
		out = append(out, mv.pane(i))
	}
	return out
}

func (m *model) viewMulti() string {
	mv := m.multi
	layout := "merged"
	if mv.split {
		layout = "split"
	}
	who := "all services"
	if mv.solo >= 0 {
		who = mv.svcs[mv.solo].name
	}
	flags := fmt.Sprintf("%s · %s · since %s · follow %s · wrap %s", layout, who, sinceOpts[mv.since], onOff(mv.follow), onOff(mv.wrap))

	var leg []string
	for i, sv := range mv.svcs {
		label := sv.name
		if i < 9 {
			label = fmt.Sprintf("%d %s", i+1, sv.name)
		}
		st := sv.style
		switch {
		case mv.solo == i:
			st = st.Bold(true).Underline(true)
		case mv.solo >= 0:
			st = dim
		}
		leg = append(leg, st.Render(label))
	}

	var body string
	if !mv.split {
		body = mv.vp.View()
	} else {
		vis := mv.visible()
		panes := mv.paneSet(vis)
		bodyH := max(m.h-3, 3)
		cols, rows, cp := grid(len(vis), m.w, bodyH)
		pw := (m.w - (cols - 1)) / cols
		ph := max(bodyH/rows-1, 2)
		sep := dim.Render(strings.TrimSuffix(strings.Repeat("│\n", ph+1), "\n"))
		var rowViews []string
		for r := 0; r < rows; r++ {
			var cols_ []string
			for c := 0; c < cols; c++ {
				if c > 0 {
					cols_ = append(cols_, sep)
				}
				idx := r*cols + c
				if idx >= len(panes) {
					cols_ = append(cols_, lipgloss.NewStyle().Width(pw).Height(ph+1).Render(""))
					continue
				}
				i := panes[idx]
				sv := mv.svcs[i]
				label := sv.name
				if i < 9 {
					label = fmt.Sprintf("%d %s", i+1, sv.name)
				}
				head := sv.style.Bold(true).Render(ansi.Truncate(label, pw, "…"))
				cols_ = append(cols_, lipgloss.NewStyle().Width(pw).Render(head+"\n"+mv.pane(i).View()))
			}
			rowViews = append(rowViews, lipgloss.JoinHorizontal(lipgloss.Top, cols_...))
		}
		body = lipgloss.JoinVertical(lipgloss.Left, rowViews...)
		if len(vis) > cp {
			flags += fmt.Sprintf(" · page %d/%d", mv.paneOff/cp+1, (len(vis)+cp-1)/cp)
		}
	}
	keys := "m merged/split · tab or 1-9 one service · 0 all · c clear · t since · f follow · w wrap · esc back"
	if mv.split {
		keys = "m merged/split · tab or 1-9 one service · 0 all · [ ] page · c clear · t since · esc back"
	}
	return m.title("linked logs "+mv.title+"  "+dim.Render(flags)) +
		m.fit(strings.Join(leg, "  ")) + "\n" + body + "\n" + m.fit(dim.Render(keys))
}
