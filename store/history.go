package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// historyMetaName is the per-slide append-only attribution log, living beside
// the version snapshots in .history/slides/<id>/. It's *.jsonl (not *.json), so
// pruneHistory — which only touches .json snapshots — never removes it.
const historyMetaName = "log.jsonl"

// HistoryMeta is the attribution for one saved version of a slide: who wrote it
// and when. The element-level "what changed" is derived by diffing the version
// snapshots themselves (in the handler), so it isn't stored here.
type HistoryMeta struct {
	Version int64  `json:"version"`
	Author  string `json:"author,omitempty"`
	TS      int64  `json:"ts"` // unix milliseconds
}

// AppendSlideHistoryMeta records that author saved version v of slide id, now.
// Best-effort and append-only; the log is trimmed to roughly the snapshot
// retention window so it ages out in step with the snapshots it annotates.
func (s *Store) AppendSlideHistoryMeta(id string, version int64, author string) error {
	if !validID(id) || version <= 0 {
		return nil
	}
	dir := filepath.Join(s.root, historyDir, slidesDir, id)
	if err := os.MkdirAll(dir, deckDPerm); err != nil {
		return err
	}
	line, err := json.Marshal(HistoryMeta{Version: version, Author: author, TS: time.Now().UnixMilli()})
	if err != nil {
		return err
	}
	p := filepath.Join(dir, historyMetaName)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, deckPerm)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	pruneHistoryMeta(p, historyKeep+1)
	return nil
}

// ReadSlideHistoryMeta returns version→meta parsed from the append log. Later
// lines win for a repeated version. Missing log is not an error.
func (s *Store) ReadSlideHistoryMeta(id string) (map[int64]HistoryMeta, error) {
	out := map[int64]HistoryMeta{}
	if !validID(id) {
		return out, nil
	}
	p := filepath.Join(s.root, historyDir, slidesDir, id, historyMetaName)
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	for _, ln := range bytes.Split(b, []byte("\n")) {
		ln = bytes.TrimSpace(ln)
		if len(ln) == 0 {
			continue
		}
		var m HistoryMeta
		if json.Unmarshal(ln, &m) == nil && m.Version > 0 {
			out[m.Version] = m
		}
	}
	return out, nil
}

// ListSlideHistoryVersions returns the retained snapshot versions for id, in
// ascending order. Missing history dir yields an empty slice, not an error.
func (s *Store) ListSlideHistoryVersions(id string) ([]int64, error) {
	if !validID(id) {
		return nil, nil
	}
	dir := filepath.Join(s.root, historyDir, slidesDir, id)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var vs []int64
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSuffix(e.Name(), ".json"), 10, 64)
		if err == nil && v > 0 {
			vs = append(vs, v)
		}
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i] < vs[j] })
	return vs, nil
}

// pruneHistoryMeta keeps only the newest `keep` lines of the append log.
func pruneHistoryMeta(path string, keep int) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := bytes.Split(bytes.TrimRight(b, "\n"), []byte("\n"))
	if len(lines) <= keep {
		return
	}
	kept := bytes.Join(lines[len(lines)-keep:], []byte("\n"))
	_ = os.WriteFile(path, append(kept, '\n'), deckPerm)
}
