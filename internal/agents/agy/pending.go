package agy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gerwim/recarto/internal/cache"
)

const pendingTTL = 24 * time.Hour

type pendingItem struct {
	Kind           string `json:"kind"` // "hint" | "read"
	StepIdx        int    `json:"stepIdx"`
	Text           string `json:"text,omitempty"`
	FilePath       string `json:"filePath,omitempty"`
	ReadRanged     bool   `json:"readRanged,omitempty"`
	TranscriptPath string `json:"transcriptPath,omitempty"`
	WorkDir        string `json:"workDir,omitempty"`
	HasFileStamp   bool   `json:"hasFileStamp,omitempty"`
	FileSize       int64  `json:"fileSize,omitempty"`
	FileModTime    int64  `json:"fileModTime,omitempty"`
}

func (a *Adapter) pendingBase() (string, error) {
	if a.PendingDir != "" {
		return a.PendingDir, nil
	}
	dir, err := cache.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "agy-pending"), nil
}

func (a *Adapter) convPendingDir(conversationID string) (string, error) {
	base, err := a.pendingBase()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(conversationID))
	return filepath.Join(base, hex.EncodeToString(sum[:])), nil
}

func randomHex16() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (a *Adapter) enqueuePending(conversationID string, item pendingItem) error {
	if conversationID == "" {
		return nil
	}
	convDir, err := a.convPendingDir(conversationID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return err
	}
	nonce := randomHex16()
	tmpPath := filepath.Join(convDir, ".tmp-"+nonce)
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	finalPath := filepath.Join(convDir, fmt.Sprintf("%010d-%s.json", max(item.StepIdx, 0), nonce))
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// drainPending atomically claims and removes all queued items for
// conversationID, returning them in stepIdx order.
func (a *Adapter) drainPending(conversationID string) ([]pendingItem, error) {
	if conversationID == "" {
		return nil, nil
	}
	convDir, err := a.convPendingDir(conversationID)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(convDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	var items []pendingItem
	for _, name := range names {
		src := filepath.Join(convDir, name)
		claimed := filepath.Join(convDir, ".claim-"+randomHex16())
		if err := os.Rename(src, claimed); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // another PreInvocation already claimed it
			}
			return items, err
		}
		data, readErr := os.ReadFile(claimed)
		_ = os.Remove(claimed)
		if readErr != nil {
			continue
		}
		var item pendingItem
		if json.Unmarshal(data, &item) == nil {
			items = append(items, item)
		}
	}
	// Remove convDir only if empty; a concurrent writer's new file keeps it intact.
	_ = os.Remove(convDir)
	return items, nil
}

func (a *Adapter) clearPending(conversationID string) {
	if conversationID == "" {
		return
	}
	convDir, err := a.convPendingDir(conversationID)
	if err != nil {
		return
	}
	_ = os.RemoveAll(convDir)
}

func prunePending(baseDir string, now time.Time, ttl time.Duration) {
	dirs, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		subDir := filepath.Join(baseDir, d.Name())
		files, err := os.ReadDir(subDir)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			if now.Sub(info.ModTime()) > ttl {
				_ = os.Remove(filepath.Join(subDir, f.Name()))
			}
		}
		// Remove subDir if empty.
		_ = os.Remove(subDir)
	}
}
