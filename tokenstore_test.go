package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pi-bridge-test-")
	if err != nil {
		panic(err)
	}
	tokenStateFile = filepath.Join(dir, "tokens.json")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestTokenStatsSurviveSaveAndLoad(t *testing.T) {
	resetTokenStats()
	path := filepath.Join(t.TempDir(), "state", "tokens.json")
	recordTokenUsage(usageRecordJSON(t, `{"Provider":"claude","Model":"claude-opus-5","AuthIndex":"a1","Detail":{"InputTokens":100,"OutputTokens":20,"CachedTokens":7,"TotalTokens":120}}`))
	if err := saveTokenStats(path); err != nil {
		t.Fatalf("save: %v", err)
	}

	resetTokenStats()
	if err := loadTokenStats(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	recordTokenUsage(usageRecordJSON(t, `{"Provider":"claude","Model":"claude-opus-5","AuthIndex":"a1","Detail":{"InputTokens":1,"OutputTokens":2,"TotalTokens":3}}`))

	snap := tokenModelSnapshot()
	if len(snap) != 1 || snap[0].Input != 101 || snap[0].Output != 22 || snap[0].Cached != 7 || snap[0].Total != 123 {
		t.Fatalf("snapshot after reload = %+v", snap)
	}
	if got := accountTokenSnapshot("a1")["claude-opus-5"]; got != 123 {
		t.Fatalf("account total = %d, want 123", got)
	}
}

func TestLoadTokenStatsMissingFileStartsEmpty(t *testing.T) {
	resetTokenStats()
	if err := loadTokenStats(filepath.Join(t.TempDir(), "absent.json")); err != nil {
		t.Fatalf("load: %v", err)
	}
	if snap := tokenModelSnapshot(); len(snap) != 0 {
		t.Fatalf("snapshot = %+v, want empty", snap)
	}
}

func TestLoadTokenStatsCorruptFileKeepsCountersEmpty(t *testing.T) {
	resetTokenStats()
	path := filepath.Join(t.TempDir(), "tokens.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := loadTokenStats(path); err == nil {
		t.Fatal("load of corrupt file returned no error")
	}
	if snap := tokenModelSnapshot(); len(snap) != 0 {
		t.Fatalf("snapshot = %+v, want empty", snap)
	}
}

func TestSaveTokenStatsSkipsUnchangedCounters(t *testing.T) {
	resetTokenStats()
	path := filepath.Join(t.TempDir(), "tokens.json")
	if err := saveTokenStats(path); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file written without any usage: %v", err)
	}
}

func TestTokenPersistenceRestartsAfterStop(t *testing.T) {
	resetTokenStats()
	startTokenPersistence()
	stopTokenPersistence()
	os.Remove(tokenStateFile)
	startTokenPersistence()
	defer stopTokenPersistence()

	recordTokenUsage(usageRecordJSON(t, `{"Provider":"claude","Model":"m","Detail":{"TotalTokens":5}}`))
	deadline := time.Now().Add(3 * tokenStateFlushInterval)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(tokenStateFile); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no periodic save after the plugin was started again")
}

func TestStopTokenPersistenceWritesTheLastRecord(t *testing.T) {
	resetTokenStats()
	startTokenPersistence()
	recordTokenUsage(usageRecordJSON(t, `{"Provider":"claude","Model":"last","Detail":{"TotalTokens":7}}`))
	stopTokenPersistence()

	resetTokenStats()
	if err := loadTokenStats(tokenStateFile); err != nil {
		t.Fatalf("load: %v", err)
	}
	snap := tokenModelSnapshot()
	if len(snap) != 1 || snap[0].Total != 7 {
		t.Fatalf("snapshot = %+v, want the last record", snap)
	}
}
