package main

import "testing"

func TestContainsToken(t *testing.T) {
	cases := []struct {
		v, n string
		want bool
	}{
		{"auth-api:50051", "auth-api", true},
		{"http://auth-api.default.svc.cluster.local", "auth-api", true},
		{"auth-api-v2", "auth-api", false},
		{"my-auth-api", "auth-api", false},
		{"gateway", "gateway", true},
	}
	for _, c := range cases {
		if got := containsToken(c.v, c.n); got != c.want {
			t.Errorf("containsToken(%q,%q)=%v want %v", c.v, c.n, got, c.want)
		}
	}
}

func TestShortPodAndTag(t *testing.T) {
	if got := shortPod("api-7d9f8b6c4-x2x9k"); got != "x2x9k" {
		t.Errorf("shortPod = %q", got)
	}
	if got := shortPod("db-0"); got != "0" {
		t.Errorf("shortPod sts = %q", got)
	}
	line := "2026-11-29T12:00:01.123456789Z GET /health 200"
	if got := tagLine(line, "x2x9k", true); got != "2026-11-29T12:00:01.123456789Z [x2x9k] GET /health 200" {
		t.Errorf("tagLine ts = %q", got)
	}
	if got := tagLine("hello", "0", false); got != "[0] hello" {
		t.Errorf("tagLine plain = %q", got)
	}
	// a line that merely looks timestamp-ish must still be tagged, not mangled
	if got := tagLine("error: boom here friends and more words", "x", true); got != "[x] error: boom here friends and more words" {
		t.Errorf("tagLine untimestamped = %q", got)
	}
}
