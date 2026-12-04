package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// tokenStateFile is relative to the host's working directory, next to the
// plugin binaries, the same place other plugins keep their state.
var tokenStateFile = filepath.Join("plugins", "pi-bridge-data", "tokens.json")

const tokenStateFlushInterval = time.Second

type tokenState struct {
	Models   []modelTokenUsage           `json:"models"`
	Accounts map[string]map[string]int64 `json:"accounts"`
}

var (
	tokenStatsDirty bool

	tokenPersistenceMu   sync.Mutex
	tokenStatsLoaded     bool
	tokenPersistenceStop chan struct{}
	tokenPersistenceDone chan struct{}
)

// startTokenPersistence loads the saved counters once per process and then
// writes them back every second while they change. The host can stop and start
// the plugin again without unloading the library, so this is restartable.
func startTokenPersistence() {
	tokenPersistenceMu.Lock()
	defer tokenPersistenceMu.Unlock()
	if tokenPersistenceStop != nil {
		return
	}
	if !tokenStatsLoaded {
		_ = loadTokenStats(tokenStateFile)
		tokenStatsLoaded = true
	}
	stop, done := make(chan struct{}), make(chan struct{})
	tokenPersistenceStop, tokenPersistenceDone = stop, done
	go func() {
		defer close(done)
		ticker := time.NewTicker(tokenStateFlushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = saveTokenStats(tokenStateFile)
			case <-stop:
				return
			}
		}
	}()
}

// stopTokenPersistence waits for a save in progress, then writes once more.
func stopTokenPersistence() {
	tokenPersistenceMu.Lock()
	stop, done := tokenPersistenceStop, tokenPersistenceDone
	tokenPersistenceStop, tokenPersistenceDone = nil, nil
	tokenPersistenceMu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	_ = saveTokenStats(tokenStateFile)
}

// loadTokenStats replaces the in-memory counters with the saved ones. A missing
// file is a first start; an unreadable one leaves the counters empty.
func loadTokenStats(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var state tokenState
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}

	models := make(map[tokenKey]*modelTokenUsage, len(state.Models))
	for _, entry := range state.Models {
		if entry.Provider == "" || entry.Model == "" {
			continue
		}
		copied := entry
		models[tokenKey{provider: entry.Provider, model: entry.Model}] = &copied
	}
	accounts := map[string]map[string]int64{}
	for authIndex, perModel := range state.Accounts {
		if authIndex != "" && len(perModel) > 0 {
			accounts[authIndex] = perModel
		}
	}

	tokenStatsMu.Lock()
	defer tokenStatsMu.Unlock()
	tokenStats = models
	accountTokenStats = accounts
	tokenStatsDirty = false
	return nil
}

// saveTokenStats writes the counters atomically when they changed since the
// last write, so a crash leaves either the previous or the new file.
func saveTokenStats(path string) error {
	tokenStatsMu.Lock()
	if !tokenStatsDirty {
		tokenStatsMu.Unlock()
		return nil
	}
	state := tokenState{Accounts: make(map[string]map[string]int64, len(accountTokenStats))}
	for _, entry := range tokenStats {
		state.Models = append(state.Models, *entry)
	}
	for authIndex, perModel := range accountTokenStats {
		copied := make(map[string]int64, len(perModel))
		for model, total := range perModel {
			copied[model] = total
		}
		state.Accounts[authIndex] = copied
	}
	tokenStatsDirty = false
	tokenStatsMu.Unlock()

	if err := writeFileAtomic(path, state); err != nil {
		tokenStatsMu.Lock()
		tokenStatsDirty = true
		tokenStatsMu.Unlock()
		return err
	}
	return nil
}

func writeFileAtomic(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
