//go:build windows

package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

type undoStep struct {
	SessionID, TurnID string
	StepIndex         int
}

var txPrefix = regexp.MustCompile("^[0-9]{8}T[0-9]{6}Z-")
var turnPattern = regexp.MustCompile("^[A-Za-z0-9_-]{1,96}$")
var errUndoInProgress = errors.New("group rollback pending recovery")

func (s undoStep) valid() bool {
	return s.StepIndex >= 0 && (s.TurnID == "" || turnPattern.MatchString(s.TurnID) && !txPrefix.MatchString(s.TurnID))
}
func newTurnID() (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return fmt.Sprintf("turn-%x", b), err
}
func (m *undoManifest) groupID() string {
	if m.TurnID == "" {
		return m.TxID
	}
	return m.TurnID
}

type undoTurn struct {
	TurnID, SessionID   string
	CreatedAt           time.Time
	Txs                 []undoManifest
	FileCount, DirCount int
	Summary             string
}
type restoreTurnResult struct {
	TurnID string
	restoreResult
	Txs []restoreResult
}
type undoTurnIntent struct {
	TurnID string   `json:"turn_id"`
	TxIDs  []string `json:"tx_ids"`
}

func intentName(id string) string { return "turn_rollback_" + id + ".json" }
func intentID(name string) (string, bool) {
	id := strings.TrimSuffix(strings.TrimPrefix(name, "turn_rollback_"), ".json")
	return id, name == intentName(id) && turnPattern.MatchString(id)
}
func (e *undoEngine) readIntent(id string) (undoTurnIntent, error) {
	var intent undoTurnIntent
	path := e.dir(intentName(id))
	pin, err := pinPath(path, false, false)
	if err != nil {
		return intent, errManifestTampered
	}
	defer pin.close()
	f, err := os.Open(path)
	if err != nil {
		return intent, errManifestTampered
	}
	defer f.Close()
	r := &io.LimitedReader{R: f, N: maxManifestBytes + 1}
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if d.Decode(&intent) != nil || d.Decode(new(any)) != io.EOF || r.N == 0 || intent.TurnID != id || len(intent.TxIDs) == 0 {
		return intent, errManifestTampered
	}
	return intent, nil
}

// The journal never supplies filesystem paths or overrides the manifest order.
func groupMembers(all []*undoManifest, id string) []*undoManifest {
	var group []*undoManifest
	for _, m := range all {
		if m.groupID() == id {
			group = append(group, m)
		}
	}
	sort.Slice(group, func(i, j int) bool {
		a, b := group[i], group[j]
		if a.StepIndex != b.StepIndex {
			return a.StepIndex > b.StepIndex
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		return a.TxID > b.TxID
	})
	return group
}
func (e *undoEngine) validateGroups(all []*undoManifest) error {
	sessions := map[string]string{}
	for _, m := range all {
		id := m.groupID()
		if s, ok := sessions[id]; ok && s != m.SessionID {
			return errManifestTampered
		}
		sessions[id] = m.SessionID
	}
	for id, intent := range e.intents {
		var ids []string
		for _, m := range groupMembers(all, id) {
			ids = append(ids, m.TxID)
		}
		if !slices.Equal(ids, intent.TxIDs) {
			return errManifestTampered
		}
	}
	return nil
}
func (t *undoTurn) add(m *undoManifest) {
	t.TurnID, t.SessionID = m.groupID(), m.SessionID
	if m.CreatedAt.After(t.CreatedAt) {
		t.CreatedAt = m.CreatedAt
	}
	t.Txs = append(t.Txs, *m)
	for _, op := range m.Ops {
		if op.Kind == opCreateDir {
			t.DirCount++
		} else {
			t.FileCount++
		}
	}
	t.Summary = fmt.Sprintf("files=%d folders=%d", t.FileCount, t.DirCount)
}
func (e *undoEngine) ListUndoableTurns(sessionID string, limit int) ([]undoTurn, error) {
	var out []undoTurn
	indices := map[[2]string]int{}
	err := e.eachStore(func(local *undoEngine, v uint32) error {
		all, err := local.loadAll(v)
		if err != nil {
			return err
		}

		for _, m := range all {
			if sessionID != "" && sessionID != m.SessionID || m.State != txCommitted && m.State != txRollingBack {
				continue
			}
			key := [2]string{m.SessionID, m.groupID()}
			i, ok := indices[key]
			if !ok {

				i = len(out)
				indices[key] = i
				out = append(out, undoTurn{})
			}
			out[i].add(m)
		}
		return nil
	})
	if err == errNoUndoStore {
		return nil, nil
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, err
}
func (e *undoEngine) LatestUndoableTurn(sessionID string) (*undoTurn, error) {
	turns, err := e.ListUndoableTurns(sessionID, 1)
	if err != nil || len(turns) == 0 {
		return nil, err
	}
	return &turns[0], nil
}
func (e *undoEngine) RestoreTurn(id string) (result restoreTurnResult, err error) {
	if err = e.allowMutation(); err != nil {
		return
	}
	if !turnPattern.MatchString(id) || txPrefix.MatchString(id) && !txPattern.MatchString(id) {
		return result, errManifestTampered
	}
	// Keep participating stores locked in a stable order through validation and rollback.
	var stores []*undoEngine
	err = e.eachStore(func(local *undoEngine, v uint32) error {
		all, err := local.loadAll(v)
		if err != nil {
			return err
		}
		if len(groupMembers(all, id)) != 0 {
			stores = append(stores, local)
		}
		return nil
	})
	if err != nil {
		return
	}
	sort.Slice(stores, func(i, j int) bool {
		return strings.ToLower(stores[i].Policy.UndoRoot) < strings.ToLower(stores[j].Policy.UndoRoot)
	})
	var groups []turnStore
	var lockNext func(int) error
	lockNext = func(i int) error {
		if i == len(stores) {
			var restoreErr error
			result, restoreErr = restoreStores(groups, id)
			return restoreErr
		}
		return stores[i].locked(false, func(local *undoEngine, v uint32) error {
			all, err := local.loadAll(v)
			if err != nil {
				return err
			}
			groups = append(groups, turnStore{local, groupMembers(all, id)})
			return lockNext(i + 1)
		})
	}
	err = lockNext(0)
	if err == errNoUndoStore {
		err = errManifestTampered
	}
	return
}
func (e *undoEngine) restoreGroup(all []*undoManifest, id string) (restoreTurnResult, error) {
	return restoreStores([]turnStore{{e, groupMembers(all, id)}}, id)
}

type turnStore struct {
	engine  *undoEngine
	members []*undoManifest
}

func restoreStores(stores []turnStore, id string) (restoreTurnResult, error) {
	result := restoreTurnResult{TurnID: id}
	if len(stores) == 0 {
		return result, errManifestTampered
	}
	owners := map[string]*undoEngine{}
	steps := map[int]*undoEngine{}
	var members []*undoManifest
	for _, store := range stores {
		if len(store.members) == 0 {
			return result, errManifestTampered
		}
		for _, m := range store.members {
			if owners[m.TxID] != nil || len(members) > 0 && members[0].SessionID != m.SessionID || steps[m.StepIndex] != nil && steps[m.StepIndex] != store.engine {
				return result, errManifestTampered
			}
			owners[m.TxID] = store.engine
			steps[m.StepIndex] = store.engine
			members = append(members, m)
		}
	}
	for _, store := range stores {
		e, group := store.engine, store.members
		path := e.dir(intentName(id))
		if _, ok := e.intents[id]; !ok {
			intent := undoTurnIntent{TurnID: id}
			for _, m := range group {
				intent.TxIDs = append(intent.TxIDs, m.TxID)
			}
			// Stage inside the package so a torn temporary file is never a root entry.
			if err := saveJSON(e.dir(group[0].TxID), path, intent); err != nil {
				return result, err
			}
		}
	}
	group := groupMembers(members, id)
	for i, m := range group {
		e := owners[m.TxID]
		r, err := e.rollback(m)
		result.Txs = append(result.Txs, r)
		result.Restored += r.Restored
		result.Conflicts = append(result.Conflicts, r.Conflicts...)
		result.Skipped = append(result.Skipped, r.Skipped...)
		if err != nil {
			// Keep the journal retryable. Count unfinished operations, including
			// earlier transactions which cannot safely run out of order.
			for _, tx := range group[i:] {
				for _, op := range tx.Ops {
					if op.OpState != opReverted && op.OpState != opConflict {
						result.Skipped = append(result.Skipped, op.target())
					}
				}
			}
			return result, err
		}
		if err = e.crash("turn_reverted", i); err != nil {
			return result, err
		}
	}
	for _, store := range stores {
		if err := os.Remove(store.engine.dir(intentName(id))); err != nil {
			return result, err
		}
	}
	return result, nil
}

// Stage the whole group, then publish one disposable directory. A crash
// before publication rolls the staged renames back on the next locked scan.
func (e *undoEngine) pruneGroup(ids []string) error {
	stage := e.dir(".prune-" + ids[0])
	if err := os.Mkdir(stage, 0700); err != nil {
		return err
	}
	pin, err := pinPath(stage, false, false)
	if err != nil {
		return errManifestTampered
	}
	for _, id := range ids {
		if err := syscall.MoveFile(u16ptr(e.dir(id)), u16ptr(filepath.Join(stage, id))); err != nil {
			pin.close()
			return errors.Join(err, e.unstage(stage))
		}
	}
	pin.close()
	name := ".init-" + ids[0]
	if err := syscall.MoveFile(u16ptr(stage), u16ptr(e.dir(name))); err != nil {
		return errors.Join(err, e.unstage(stage))
	}
	return e.prune(name)
}
func (e *undoEngine) unstage(stage string) error {
	pin, err := pinPath(stage, false, false)
	if err != nil {
		return errManifestTampered
	}
	defer pin.close()
	entries, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	for _, d := range entries {
		if !d.IsDir() || !txPattern.MatchString(d.Name()) {
			return errManifestTampered
		}
		path := filepath.Join(stage, d.Name())
		if _, err = packageBytes(path); err != nil {
			return err
		}
		if err = syscall.MoveFile(u16ptr(path), u16ptr(e.dir(d.Name()))); err != nil {
			return err
		}
	}
	pin.close()
	return os.Remove(stage)
}
