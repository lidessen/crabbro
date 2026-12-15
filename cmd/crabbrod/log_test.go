package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testLog(t *testing.T, limit int64) *rotatingLog {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(t.TempDir(), "crabbrod.log"), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return &rotatingLog{file: f, limit: limit, backups: 3}
}

func TestLogRetention(t *testing.T) {
	w := testLog(t, 4)
	if _, err := w.file.WriteString("old-0000"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"11", "11", "2222", "3333", "4444"} {
		if _, err := w.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	for suffix, want := range map[string]string{"": "4444", ".1": "3333", ".2": "2222", ".3": "1111"} {
		got, err := os.ReadFile(w.file.Name() + suffix)
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", suffix, got, err)
		}
	}
	if _, err := os.Stat(w.file.Name() + ".4"); !os.IsNotExist(err) {
		t.Fatal("unexpected extra backup")
	}
}

func TestConcurrentLogRotation(t *testing.T) {
	w := testLog(t, 100)
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			if _, err := fmt.Fprintf(w, "%03d\n", i); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var all string
	for _, suffix := range []string{"", ".1", ".2", ".3"} {
		b, err := os.ReadFile(w.file.Name() + suffix)
		if err != nil || len(b) != 100 {
			t.Fatalf("%s: %d %v", suffix, len(b), err)
		}
		all += string(b)
	}
	for i := range 100 {
		if strings.Count(all, fmt.Sprintf("%03d\n", i)) != 1 {
			t.Errorf("missing or repeated %d", i)
		}
	}
}

func TestDaemonLogRedirect(t *testing.T) {
	w := testLog(t, 4)
	restore, err := setupDaemonLog(filepath.Dir(w.file.Name()), w.file)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	active, ok := log.Writer().(*rotatingLog)
	if !ok {
		t.Fatal("redirected stderr did not enable rotation")
	}
	active.limit = 4
	if _, err := active.Write([]byte("12345678")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.file.WriteString("!"); err != nil {
		t.Fatal(err)
	}
	for suffix, want := range map[string]string{"": "5678!", ".1": "1234"} {
		got, err := os.ReadFile(w.file.Name() + suffix)
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", suffix, got, err)
		}
	}
}
