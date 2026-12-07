package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// kind is a resource type shown as a tab in the browser.
type kind struct {
	label string // tab label
	res   string // kubectl resource name
}

var kinds = []kind{
	{"Deployments", "deploy"},
	{"StatefulSets", "sts"},
	{"Pods", "pod"},
	{"Services", "svc"},
	{"Secrets", "secret"},
}

func (k kind) workload() bool { return k.res == "deploy" || k.res == "sts" }

// scope pins every kubectl call to an explicit context and namespace, so the
// TUI never touches the user's global kubeconfig (other terminals are safe).
type scope struct{ ctx, ns string }

func (s scope) cmd(c context.Context, args ...string) *exec.Cmd {
	var a []string
	if s.ctx != "" {
		a = append(a, "--context", s.ctx)
	}
	if s.ns != "" {
		a = append(a, "-n", s.ns)
	}
	return exec.CommandContext(c, "kubectl", append(a, args...)...)
}

func (s scope) out(args ...string) (string, error) {
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := s.cmd(c, args...)
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return string(b), nil
}

// plain runs kubectl without scope flags (config / context discovery).
func plain(args ...string) (string, error) {
	b, err := exec.Command("kubectl", args...).Output()
	return strings.TrimSpace(string(b)), err
}

func contexts() ([]string, error) {
	o, err := plain("config", "get-contexts", "-o", "name")
	if err != nil {
		return nil, err
	}
	return strings.Fields(o), nil
}

func contextNamespace(ctx string) string {
	o, _ := plain("config", "view", "--minify", "--context", ctx, "-o", "jsonpath={..namespace}")
	if o == "" {
		return "default"
	}
	return o
}

func (s scope) namespaces() ([]string, error) {
	o, err := s.out("get", "ns", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return nil, err
	}
	return strings.Fields(o), nil
}

// item is one row in the browser.
type item struct {
	name, desc, selector, labels string
	ports                        []int
}

func (i item) Title() string       { return i.name }
func (i item) Description() string { return i.desc }
func (i item) FilterValue() string { return i.name + " " + i.desc }

type containerSpec struct {
	Image string `json:"image"`
	Ports []struct {
		ContainerPort int `json:"containerPort"`
	} `json:"ports"`
}

type kobj struct {
	Metadata struct {
		Name    string            `json:"name"`
		Created time.Time         `json:"creationTimestamp"`
		Labels  map[string]string `json:"labels"`
	} `json:"metadata"`
	Type string            `json:"type"`
	Data map[string]string `json:"data"`
	Spec struct {
		Replicas *int            `json:"replicas"`
		Selector json.RawMessage `json:"selector"`
		Type     string          `json:"type"`
		Ports    []struct {
			Port int `json:"port"`
		} `json:"ports"`
		Template struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Containers []containerSpec `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
		Containers []containerSpec `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase           string `json:"phase"`
		ReadyReplicas   int    `json:"readyReplicas"`
		UpdatedReplicas int    `json:"updatedReplicas"`
		Containers      []struct {
			Ready        bool `json:"ready"`
			RestartCount int  `json:"restartCount"`
			State        struct {
				Waiting *struct {
					Reason string `json:"reason"`
				} `json:"waiting"`
			} `json:"state"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

func (s scope) items(k kind) ([]item, error) {
	o, err := s.out("get", k.res, "-o", "json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []kobj `json:"items"`
	}
	if err := json.Unmarshal([]byte(o), &list); err != nil {
		return nil, err
	}
	out := make([]item, 0, len(list.Items))
	for _, o := range list.Items {
		out = append(out, toItem(k, o))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

func toItem(k kind, o kobj) item {
	it := item{name: o.Metadata.Name}
	age := humanAge(o.Metadata.Created)
	var parts []string
	switch {
	case k.workload():
		want := 1
		if o.Spec.Replicas != nil {
			want = *o.Spec.Replicas
		}
		p := fmt.Sprintf("%d/%d ready", o.Status.ReadyReplicas, want)
		if o.Status.UpdatedReplicas < want || o.Status.ReadyReplicas < want {
			p += " (updating)"
		}
		parts = append(parts, p)
		if cs := o.Spec.Template.Spec.Containers; len(cs) > 0 {
			parts = append(parts, imageTag(cs[0].Image))
			it.ports = containerPorts(cs)
		}
		it.selector = selectorString(o.Spec.Selector)
		it.labels = labelString(o.Spec.Template.Metadata.Labels)
	case k.res == "pod":
		state := o.Status.Phase
		ready, restarts := 0, 0
		for _, c := range o.Status.Containers {
			if c.Ready {
				ready++
			}
			restarts += c.RestartCount
			if c.State.Waiting != nil {
				state = c.State.Waiting.Reason
			}
		}
		parts = append(parts, state, fmt.Sprintf("%d/%d ready", ready, len(o.Spec.Containers)))
		if restarts > 0 {
			parts = append(parts, fmt.Sprintf("%d restarts", restarts))
		}
		it.ports = containerPorts(o.Spec.Containers)
		it.labels = labelString(o.Metadata.Labels)
	case k.res == "svc":
		parts = append(parts, o.Spec.Type)
		for _, p := range o.Spec.Ports {
			it.ports = append(it.ports, p.Port)
		}
		it.selector = selectorString(o.Spec.Selector)
	case k.res == "secret":
		parts = append(parts, o.Type, fmt.Sprintf("%d keys", len(o.Data)))
	}
	it.desc = strings.Join(append(parts, age), " · ")
	return it
}

func containerPorts(cs []containerSpec) []int {
	var ps []int
	for _, c := range cs {
		for _, p := range c.Ports {
			ps = append(ps, p.ContainerPort)
		}
	}
	return ps
}

// selectorString handles both {matchLabels:{..}} (workloads) and a flat label
// map (services), returning "k=v,k2=v2".
func selectorString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var ml struct {
		MatchLabels map[string]string `json:"matchLabels"`
	}
	m := map[string]string{}
	if json.Unmarshal(raw, &ml) == nil && ml.MatchLabels != nil {
		m = ml.MatchLabels
	} else {
		_ = json.Unmarshal(raw, &m)
	}
	var kv []string
	for k, v := range m {
		kv = append(kv, k+"="+v)
	}
	sort.Strings(kv)
	return strings.Join(kv, ",")
}

func imageTag(img string) string {
	if i := strings.LastIndex(img, "/"); i >= 0 {
		img = img[i+1:]
	}
	return img
}

func humanAge(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// secretData fetches and base64-decodes one secret.
func (s scope) secretData(name string) ([]string, map[string][]byte, error) {
	o, err := s.out("get", "secret", name, "-o", "json")
	if err != nil {
		return nil, nil, err
	}
	var obj kobj
	if err := json.Unmarshal([]byte(o), &obj); err != nil {
		return nil, nil, err
	}
	vals := map[string][]byte{}
	var keys []string
	for k, v := range obj.Data {
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, nil, fmt.Errorf("decoding %s: %w", k, err)
		}
		vals[k] = b
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, vals, nil
}

// target returns the kubectl "type/name" for an item, e.g. deploy/api.
func target(k kind, it item) string { return k.res + "/" + it.name }

// logArgs builds `kubectl logs` args. Workloads and services stream every
// replica via their label selector; pods stream directly.
func logArgs(k kind, it item, since string) ([]string, error) {
	a := []string{"logs", "-f", "--tail=2000", "--max-log-requests=20"}
	if since != "all" {
		a = append(a, "--since="+since)
	}
	if k.res == "pod" {
		return append(a, it.name, "--all-containers=true"), nil
	}
	if it.selector == "" {
		return nil, fmt.Errorf("%s has no label selector, can't find its pods", it.name)
	}
	return append(a, "-l", it.selector, "--prefix"), nil
}

// logStream runs a command and delivers its combined output line by line.
type logStream struct {
	ch     chan string
	cancel context.CancelFunc
}

func (s scope) stream(args []string) *logStream {
	ctx, cancel := context.WithCancel(context.Background())
	st := &logStream{ch: make(chan string, 1024), cancel: cancel}
	go func() {
		defer close(st.ch)
		pr, pw := io.Pipe()
		cmd := s.cmd(ctx, args...)
		cmd.Stdout, cmd.Stderr = pw, pw
		if err := cmd.Start(); err != nil {
			st.send(ctx, "error: "+err.Error())
			return
		}
		go func() { err := cmd.Wait(); pw.CloseWithError(err) }()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			if !st.send(ctx, sc.Text()) {
				return
			}
		}
		if err := sc.Err(); err != nil && ctx.Err() == nil {
			st.send(ctx, "error: "+err.Error())
		}
		if ctx.Err() == nil {
			st.send(ctx, "── stream ended ──")
		}
	}()
	return st
}

func (st *logStream) send(ctx context.Context, line string) bool {
	select {
	case st.ch <- line:
		return true
	case <-ctx.Done():
		return false
	}
}

func labelString(m map[string]string) string {
	var kv []string
	for k, v := range m {
		kv = append(kv, k+"="+v)
	}
	sort.Strings(kv)
	return strings.Join(kv, ",")
}

func parseLabels(s string) map[string]string {
	m := map[string]string{}
	for _, p := range strings.Split(s, ",") {
		if k, v, ok := strings.Cut(p, "="); ok {
			m[k] = v
		}
	}
	return m
}

// servicesFor returns services whose selector matches the given pod labels.
func (s scope) servicesFor(labels string) ([]item, error) {
	svcs, err := s.items(kinds[3]) // kinds[3] is Services
	if err != nil {
		return nil, err
	}
	have := parseLabels(labels)
	var out []item
	for _, sv := range svcs {
		sel := parseLabels(sv.selector)
		ok := sv.selector != ""
		for k, v := range sel {
			if have[k] != v {
				ok = false
			}
		}
		if ok {
			out = append(out, sv)
		}
	}
	return out, nil
}

// canCreateSecrets asks the API server whether the current user may create
// secrets in this namespace.
func (s scope) canCreateSecrets() (bool, error) {
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := s.cmd(c, "auth", "can-i", "create", "secrets")
	cmd.Stderr = &stderr
	out, err := cmd.Output() // exits 1 with "no" on stdout when denied
	switch strings.TrimSpace(string(out)) {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	}
	if err != nil && strings.TrimSpace(stderr.String()) != "" {
		return false, errors.New(strings.TrimSpace(stderr.String()))
	}
	return false, fmt.Errorf("unexpected answer %q", strings.TrimSpace(string(out)))
}

// createSecret creates an Opaque secret. The manifest goes over stdin so
// values never appear in the process list. It fails if the secret exists.
func (s scope) createSecret(name string, data map[string][]byte, extra ...string) error {
	enc := make(map[string]string, len(data))
	for k, v := range data {
		enc[k] = base64.StdEncoding.EncodeToString(v)
	}
	manifest, err := json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]string{"name": name},
		"type":       "Opaque",
		"data":       enc,
	})
	if err != nil {
		return err
	}
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := s.cmd(c, append([]string{"create", "-f", "-"}, extra...)...)
	cmd.Stdin = bytes.NewReader(manifest)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if _, err := cmd.Output(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}
