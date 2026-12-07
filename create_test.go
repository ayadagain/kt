package main

import (
	"os"
	"testing"
)

// Needs a reachable cluster; uses a server-side dry run so nothing is created.
func TestCreateSecretDryRun(t *testing.T) {
	if os.Getenv("KT_LIVE") == "" {
		t.Skip("set KT_LIVE=1 to run against the current cluster")
	}
	ctx, _ := plain("config", "current-context")
	s := scope{ctx: ctx, ns: contextNamespace(ctx)}
	ok, err := s.canCreateSecrets()
	t.Logf("can create: %v err: %v", ok, err)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return
	}
	err = s.createSecret("kt-dryrun-test", map[string][]byte{"a": []byte("x"), "bin": {0, 1, 2}}, "--dry-run=server")
	if err != nil {
		t.Fatal(err)
	}
}
