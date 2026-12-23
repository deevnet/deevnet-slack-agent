package sessions

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSetSurvivesReopening(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state", "sessions.json")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("1766500000.000100"); ok {
		t.Fatal("an empty store has a session")
	}
	if err := s.Set("1766500000.000100", "s-1"); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := s2.Get("1766500000.000100"); !ok || id != "s-1" {
		t.Fatalf("after reopening: %q, %v", id, ok)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("store mode %04o is readable by others", info.Mode().Perm())
	}
}

func TestACorruptStoreIsAnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p); err == nil {
		t.Fatal("opened a corrupt store")
	}
}

func TestAutoIsKeptPerThread(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sessions.json")
	s, _ := Open(p)
	if err := s.SetAuto("100.1", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("100.1", "s-1"); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if !s2.Auto("100.1") || s2.Auto("200.1") {
		t.Fatal("auto mode not kept per thread")
	}
	if id, _ := s2.Get("100.1"); id != "s-1" {
		t.Fatalf("session = %q", id)
	}
	if err := s2.SetAuto("100.1", false); err != nil || s2.Auto("100.1") {
		t.Fatal("could not go back to manual")
	}
}

func TestTheFirstFormatStillReads(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(p, []byte(`{"100.1": "s-old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := s.Get("100.1"); !ok || id != "s-old" || s.Auto("100.1") {
		t.Fatalf("got %q %v", id, ok)
	}
}
