package main

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"unicode"
)

// link is one detected relationship between a workload and the one being
// inspected. dir is "self", "up" (it calls us) or "down" (we call it).
type link struct {
	name     string
	dir      string
	kind     string // self, exact, inferred, amb
	ev       string // evidence: the env var behind the link
	selector string // pod label selector, used to stream its logs
	on       bool
	group    string // links sharing a group are alternatives: pick exactly one
}

type wl struct {
	name  string
	match map[string]string
	tmpl  map[string]string
	env   [][2]string
}

type wlList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Selector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"selector"`
			Template struct {
				Metadata struct {
					Labels map[string]string `json:"labels"`
				} `json:"metadata"`
				Spec struct {
					Containers []struct {
						Env []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	} `json:"items"`
}

type svcList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Selector map[string]string `json:"selector"`
		} `json:"spec"`
	} `json:"items"`
}

// Env var name parts that say "how" to reach a service, not "which" one.
var stopTok = toSet("grpc", "ip", "url", "host", "addr", "address", "port", "http", "https",
	"service", "svc", "base", "endpoint", "api", "server", "client", "uri", "dns",
	"target", "internal", "external", "dev", "test", "staging", "prod", "env", "path")

// Workload name parts that are environment/convention noise.
var nameNoise = toSet("service", "svc", "dev", "test", "staging", "prod")

func toSet(s ...string) map[string]bool {
	m := make(map[string]bool, len(s))
	for _, x := range s {
		m[x] = true
	}
	return m
}

func tokens(s string, drop map[string]bool) []string {
	var out []string
	for _, t := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if !drop[t] {
			out = append(out, t)
		}
	}
	return out
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	m := toSet(a...)
	for _, x := range b {
		if !m[x] {
			return false
		}
	}
	return true
}

func subsetTokens(a, b []string) bool {
	m := toSet(b...)
	for _, x := range a {
		if !m[x] {
			return false
		}
	}
	return len(a) > 0
}

func labelSubset(sel, labels map[string]string) bool {
	if len(sel) == 0 {
		return false
	}
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// containsToken reports whether name appears in v as a whole token, so
// "auth-api" doesn't match inside "auth-api-v2".
func containsToken(v, name string) bool {
	for from := 0; ; {
		i := strings.Index(v[from:], name)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(name)
		before := i == 0 || !isNameChar(rune(v[i-1]))
		after := end == len(v) || !(isNameChar(rune(v[end])) && v[end] != '_')
		if before && after {
			return true
		}
		from = i + 1
	}
}

func isNameChar(r rune) bool {
	return r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

type edge struct {
	kind, ev string
	on       bool
}

var kindRank = map[string]int{"amb": 1, "inferred": 2, "exact": 3}

// links finds who calls the given resource and who it calls. Detection is
// static: env vars of every workload in the namespace are matched against
// service names (exact), or, for values pointing at a shared gateway, the
// env var's own name is matched against workload names (inferred).
func (s scope) links(k kind, it item) ([]link, error) {
	wOut, err := s.out("get", "deploy,sts", "-o", "json")
	if err != nil {
		return nil, err
	}
	sOut, err := s.out("get", "svc", "-o", "json")
	if err != nil {
		return nil, err
	}
	var wlj wlList
	var svj svcList
	if err := json.Unmarshal([]byte(wOut), &wlj); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(sOut), &svj); err != nil {
		return nil, err
	}

	var ws []wl
	for _, o := range wlj.Items {
		w := wl{name: o.Metadata.Name, match: o.Spec.Selector.MatchLabels, tmpl: o.Spec.Template.Metadata.Labels}
		for _, c := range o.Spec.Template.Spec.Containers {
			for _, e := range c.Env {
				if e.Value != "" {
					w.env = append(w.env, [2]string{e.Name, e.Value})
				}
			}
		}
		ws = append(ws, w)
	}
	byName := map[string]*wl{}
	for i := range ws {
		byName[ws[i].name] = &ws[i]
	}

	// Which workloads sit behind each service.
	owners := map[string][]string{}
	var svcNames []string
	for _, sv := range svj.Items {
		n := sv.Metadata.Name
		svcNames = append(svcNames, n)
		for _, w := range ws {
			if labelSubset(sv.Spec.Selector, w.tmpl) {
				owners[n] = append(owners[n], w.name)
			}
		}
	}
	sort.Slice(svcNames, func(i, j int) bool { return len(svcNames[i]) > len(svcNames[j]) })

	// A service referenced by a big share of workloads is a gateway: its name
	// says nothing about the real target, so those values go through inference.
	refs := map[string]int{}
	for _, w := range ws {
		seen := map[string]bool{}
		for _, e := range w.env {
			for _, n := range svcNames {
				if len(n) > 3 && !seen[n] && containsToken(e[1], n) {
					seen[n] = true
					refs[n]++
				}
			}
		}
	}
	gateway := map[string]bool{}
	for n, c := range refs {
		if c >= max(10, len(ws)/5) {
			gateway[n] = true
		}
	}

	// Which workload does the user mean?
	var centers []string
	switch {
	case k.workload():
		centers = []string{it.name}
	case k.res == "pod":
		lbl := parseLabels(it.labels)
		for _, w := range ws {
			if labelSubset(w.match, lbl) {
				centers = append(centers, w.name)
			}
		}
	case k.res == "svc":
		sel := parseLabels(it.selector)
		for _, w := range ws {
			if labelSubset(sel, w.tmpl) {
				centers = append(centers, w.name)
			}
		}
	}
	if len(centers) == 0 || byName[centers[0]] == nil {
		return nil, errors.New("couldn't find the deployment or statefulset behind " + it.name)
	}

	edges := map[[2]string]*edge{}
	add := func(a, b, kind, ev string, on bool) {
		if a == b {
			return
		}
		key := [2]string{a, b}
		if e := edges[key]; e != nil {
			switch {
			case kindRank[kind] > kindRank[e.kind]:
				*e = edge{kind, ev, on}
			case kindRank[kind] == kindRank[e.kind]:
				e.on = e.on || on
			}
			return
		}
		edges[key] = &edge{kind, ev, on}
	}

	for _, a := range ws {
		for _, e := range a.env {
			name, val := e[0], e[1]
			hit, viaGateway := "", false
			for _, n := range svcNames {
				if len(n) > 3 && containsToken(val, n) {
					if gateway[n] {
						viaGateway = true
						continue
					}
					hit = n
					break
				}
			}
			if hit != "" {
				targets := owners[hit]
				if len(targets) == 0 && byName[hit] != nil {
					targets = []string{hit}
				}
				for _, t := range targets {
					add(a.name, t, "exact", name, true)
				}
				continue
			}
			if !viaGateway {
				continue
			}
			toks := tokens(name, stopTok)
			if len(toks) == 0 {
				continue
			}
			var exact, loose []*wl
			for i := range ws {
				b := &ws[i]
				if b.name == a.name {
					continue
				}
				if sameSet(tokens(b.name, nameNoise), toks) {
					exact = append(exact, b)
				} else if subsetTokens(toks, tokens(b.name, nil)) {
					loose = append(loose, b)
				}
			}
			switch {
			case len(exact) == 1:
				add(a.name, exact[0].name, "inferred", name, true)
			case len(exact) > 1:
				sortByLen(exact)
				for _, b := range exact {
					add(a.name, b.name, "amb", name, false)
				}
			case len(loose) >= 1 && len(loose) <= 3:
				sortByLen(loose)
				for _, b := range loose {
					add(a.name, b.name, "amb", name, false)
				}
			}
		}
	}

	isCenter := toSet(centers...)
	sel := func(n string) string { return labelString(byName[n].match) }
	out := []link{}
	for _, c := range centers {
		out = append(out, link{name: c, dir: "self", kind: "self", selector: sel(c), on: true})
	}
	seen := map[string]bool{}
	for dir, pick := range map[string]func(k [2]string) (string, bool){
		"up":   func(k [2]string) (string, bool) { return k[0], isCenter[k[1]] },
		"down": func(k [2]string) (string, bool) { return k[1], isCenter[k[0]] },
	} {
		var part []link
		for key, e := range edges {
			other, ok := pick(key)
			if !ok || isCenter[other] || seen[dir+other] {
				continue
			}
			seen[dir+other] = true
			lk := link{name: other, dir: dir, kind: e.kind, ev: e.ev, selector: sel(other), on: e.on}
			if e.kind == "amb" {
				lk.group = dir + "|" + e.ev
				if dir == "up" {
					lk.group = dir + "|" + other + "|" + e.ev
				}
			}
			part = append(part, lk)
		}
		sort.Slice(part, func(i, j int) bool { return part[i].name < part[j].name })
		out = append(out, part...)
	}
	// A "choice" with a single option is just a weak guess, not a question.
	size := map[string]int{}
	for _, lk := range out {
		if lk.group != "" {
			size[lk.group]++
		}
	}
	for i := range out {
		if out[i].group != "" && size[out[i].group] == 1 {
			out[i].group, out[i].kind, out[i].on = "", "inferred", true
		}
	}
	// stable group order: up before down
	sort.SliceStable(out, func(i, j int) bool { return dirOrder(out[i].dir) < dirOrder(out[j].dir) })
	return out, nil
}

func dirOrder(d string) int {
	switch d {
	case "self":
		return 0
	case "up":
		return 1
	}
	return 2
}

func sortByLen(ws []*wl) {
	sort.Slice(ws, func(i, j int) bool {
		a, b := len(tokens(ws[i].name, nil)), len(tokens(ws[j].name, nil))
		if a != b {
			return a < b
		}
		return ws[i].name < ws[j].name
	})
}
