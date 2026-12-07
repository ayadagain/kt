package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// `kubectl logs -f -l <selector>` only follows the pods that exist when it
// starts, so replicas created later (rollouts, scale-ups, restarts) are never
// seen. follow() instead watches the selector and attaches one stream per pod,
// including pods that appear after it started.

const pollEvery = 5 * time.Second

type podInfo struct {
	name, phase, reason string
	terminating         bool
}

func (s scope) pods(ctx context.Context, selector string) ([]podInfo, error) {
	b, err := s.cmd(ctx, "get", "pods", "-l", selector, "-o", "json").Output()
	if err != nil {
		return nil, err
	}
	var l struct {
		Items []struct {
			Metadata struct {
				Name     string  `json:"name"`
				Deleting *string `json:"deletionTimestamp"`
			} `json:"metadata"`
			Status struct {
				Phase      string `json:"phase"`
				Containers []struct {
					State struct {
						Waiting *struct {
							Reason string `json:"reason"`
						} `json:"waiting"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	var out []podInfo
	for _, p := range l.Items {
		pi := podInfo{name: p.Metadata.Name, phase: p.Status.Phase, terminating: p.Metadata.Deleting != nil}
		for _, c := range p.Status.Containers {
			if c.State.Waiting != nil {
				pi.reason = c.State.Waiting.Reason
			}
		}
		out = append(out, pi)
	}
	return out, nil
}

// shortPod is the part of a pod name that tells replicas apart:
// api-7d9f8b6c4-x2x9k -> x2x9k, mongo-0 -> 0.
func shortPod(name string) string {
	if i := strings.LastIndexByte(name, '-'); i >= 0 && i < len(name)-1 {
		return name[i+1:]
	}
	return name
}

// tagLine puts "[pod]" in front of the message. With timestamps on, the tag
// goes after the timestamp so the line still sorts.
func tagLine(line, tag string, ts bool) string {
	if ts {
		if _, _, ok := splitTS(line); ok {
			i := strings.IndexByte(line, ' ')
			return line[:i] + " [" + tag + "] " + line[i+1:]
		}
	}
	return "[" + tag + "] " + line
}

// follow streams every pod matching selector, now and later. ts adds
// timestamps; always tags every line with its pod even when only one replica
// exists (otherwise tags appear only while a service has several).
func (s scope) follow(selector, since string, tail int, ts, always bool) *logStream {
	ctx, cancel := context.WithCancel(context.Background())
	st := &logStream{ch: make(chan string, 1024), cancel: cancel}
	go func() {
		var wg sync.WaitGroup
		var multi atomic.Bool
		state := map[string]string{} // pod -> "following" or the last pending reason reported
		first := true

		poll := func() {
			pods, err := s.pods(ctx, selector)
			if err != nil {
				if ctx.Err() == nil && first {
					st.send(ctx, "error: "+err.Error())
				}
				return
			}
			live := 0
			for _, p := range pods {
				if !p.terminating {
					live++
				}
			}
			multi.Store(live > 1)
			for _, p := range pods {
				if state[p.name] == "following" || (p.terminating && state[p.name] == "") {
					continue
				}
				switch p.phase {
				case "Running", "Succeeded", "Failed":
					state[p.name] = "following"
					wg.Add(1)
					go func(name string, initial bool) {
						defer wg.Done()
						s.podStream(ctx, st, name, since, tail, initial, ts, always, &multi)
					}(p.name, first)
				default:
					why := p.phase
					if p.reason != "" {
						why = p.reason
					}
					if state[p.name] != why {
						state[p.name] = why
						st.send(ctx, tagLine("pod is "+why, shortPod(p.name), false))
					}
				}
			}
			first = false
		}

		poll()
		t := time.NewTicker(pollEvery)
		defer t.Stop()
	loop:
		for {
			select {
			case <-ctx.Done():
				break loop
			case <-t.C:
				poll()
			}
		}
		wg.Wait()
		close(st.ch)
	}()
	return st
}

func (s scope) podStream(ctx context.Context, st *logStream, pod, since string, tail int, initial, ts, always bool, multi *atomic.Bool) {
	args := []string{"logs", "-f", pod}
	if ts {
		args = append(args, "--timestamps")
	}
	if initial {
		args = append(args, fmt.Sprintf("--tail=%d", tail))
	} // pods that appear later are read from their start
	if since != "all" {
		args = append(args, "--since="+since)
	}
	tag := shortPod(pod)

	pr, pw := io.Pipe()
	cmd := s.cmd(ctx, args...)
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		st.send(ctx, "error: "+err.Error())
		return
	}
	go func() { pw.CloseWithError(cmd.Wait()) }()

	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "Defaulted container") {
			continue
		}
		if always || multi.Load() {
			line = tagLine(line, tag, ts)
		}
		if !st.send(ctx, line) {
			return
		}
	}
	if ctx.Err() == nil {
		st.send(ctx, tagLine("── pod ended ──", tag, false))
	}
}
