package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestBackupLiveRestore(t *testing.T) {
	s, receiver, _ := noteReceiver(t)
	approved, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, approved, "delivered")
	rejected, _ := decideDelivery(t, s, "local", "reject")
	dir := t.TempDir()
	dest := filepath.Join(dir, "awaitok.db")
	backup := func() *exec.Cmd {
		cmd := exec.Command(s.cmd.Path, "backup", "--output", dest)
		cmd.Dir = s.cmd.Dir
		cmd.Stderr = os.Stderr
		return cmd
	}
	cmd := backup()
	check(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var concurrentID string
writing:
	for {
		concurrentID = s.pendingID(t, "demo", `{"connection":"local","payload":{"title":"Concurrent","content":"Hello"}}`)
		select {
		case err := <-done:
			check(t, err)
			break writing
		default:
		}
	}
	expectReviewState(t, s, "/actions/"+concurrentID, "pending")
	if err := backup().Run(); err == nil {
		t.Fatal("overwrote existing snapshot")
	}
	info, err := os.Stat(dest)
	check(t, err)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	for _, name := range []string{"awaitok", "deployment.json", "note.create.json"} {
		check(t, os.Link(filepath.Join(s.cmd.Dir, name), filepath.Join(dir, name)))
	}
	recovered := serveFixture(t, dir, s.key)
	expectDelivery(t, recovered, approved, "delivered")
	expectReviewState(t, recovered, "/actions/"+rejected, "rejected")
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 {
		t.Fatal(len(notes))
	}
}
