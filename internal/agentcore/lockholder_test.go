package agentcore

import (
	"os"
	"testing"
)

func TestLockHolderNamesTheHolderAndItsPid(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))

	if owner, pid := LockHolder(); owner != "" || pid != 0 {
		t.Fatalf("no holder: got %q pid %d", owner, pid)
	}
	l, err := AcquireInstanceLock("Ourchive background service")
	if err != nil {
		t.Fatal(err)
	}
	if owner, pid := LockHolder(); owner != "Ourchive background service" || pid != os.Getpid() {
		t.Fatalf("holder %q pid %d, want this process", owner, pid)
	}
	l.Release()
	if owner, pid := LockHolder(); owner != "" || pid != 0 {
		t.Fatalf("after release: %q pid %d", owner, pid)
	}

	for line, want := range map[string]struct {
		owner string
		pid   int
	}{
		"ourchive-agent pid 42": {"ourchive-agent", 42},
		"older build":           {"older build", 0},
		"x pid nope":            {"x pid nope", 0},
		"x pid -3":              {"x pid -3", 0},
	} {
		if owner, pid := parseHolder(line); owner != want.owner || pid != want.pid {
			t.Errorf("parseHolder(%q) = %q, %d; want %q, %d", line, owner, pid, want.owner, want.pid)
		}
	}
}
