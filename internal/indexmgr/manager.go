package indexmgr

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

// GenerationRecord tracks one Blue-Green generation on disk.
type GenerationRecord struct {
	GenerationID    string `json:"generation_id"`
	Epoch           uint64 `json:"epoch"`
	Sequence        uint64 `json:"sequence"`
	SchemaVersion   uint32 `json:"schema_version"`
	AnalyzerVersion uint64 `json:"analyzer_version"`
	CreatedAtUnix   int64  `json:"created_at_unix"`
	RetiredAtUnix   *int64 `json:"retired_at_unix,omitempty"`
}

// State is the durable Blue-Green generation state persisted in generation_state.json.
type State struct {
	ActiveGeneration string                      `json:"active_generation"`
	ActiveEpoch      uint64                      `json:"active_epoch"`
	Generations      map[string]GenerationRecord `json:"generations"`
}

type stateEnvelope struct {
	Checksum string `json:"state_checksum"`
	State    State  `json:"state"`
}

// Manager coordinates Blue-Green generation build, activation, rollback, and crash recovery.
type Manager struct {
	root   string
	engine *analyzer.Engine
	store  *storage.Store
	idx    *index.Index
	mu     sync.Mutex
	state  State
	// prepSeq keeps prepared generation IDs unique within one millisecond.
	prepSeq atomic.Uint64
}

// OpenManager opens or initializes a Blue-Green generation manager under root/generations.
func OpenManager(root string, eng *analyzer.Engine, store *storage.Store) (*Manager, bool, error) {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	genRoot := filepath.Join(root, "generations")
	if err := os.MkdirAll(genRoot, 0o755); err != nil {
		return nil, false, domain.WrapError(domain.ErrKindIndex, "create generations dir", err)
	}
	storage.CleanupStaleTemps(genRoot)

	idx := index.NewInMemory("gen-bootstrap", eng)
	m := &Manager{
		root:   genRoot,
		engine: eng,
		store:  store,
		idx:    idx,
		state: State{
			Generations: make(map[string]GenerationRecord),
		},
	}

	recovered := false
	if st, err := m.loadState(); err == nil {
		m.state = st
		if st.ActiveGeneration != "" {
			rec, ok := st.Generations[st.ActiveGeneration]
			if ok && rec.SchemaVersion == index.SchemaVersion && rec.AnalyzerVersion == eng.Version() {
				genDir := filepath.Join(genRoot, st.ActiveGeneration)
				if snap, err := index.LoadFromDir(genDir, eng); err == nil {
					idx.SwapSnapshot(snap)
					recovered = true
				}
			}
		}
		// Only with a trusted state: finish deletions an earlier run could not
		// complete (a mapped segment on Windows, or a crash mid-build).
		m.removeOrphanGenerationsLocked()
	}

	return m, recovered, nil
}

// Index returns the live lock-free search Index managed by this Manager.
func (m *Manager) Index() *index.Index {
	return m.idx
}

// ActiveGeneration returns the currently active generation ID and epoch.
func (m *Manager) ActiveGeneration() (string, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.ActiveGeneration, m.state.ActiveEpoch
}

// RebuildAndActivate builds a new Blue-Green generation from store, persists it, and activates it atomically.
func (m *Manager) RebuildAndActivate() (GenerationRecord, error) {
	load := m.store.BodyLoader()
	return m.rebuildAndActivate(m.store.ListDocumentMetas(), func(d *domain.Document) error {
		// A damaged body must not stop the server from starting: the document
		// stays findable by its title and metadata.
		_ = load(d)
		return nil
	})
}

// UpdateAndActivate activates a generation that differs from the active one
// only in the changed (or removed) documents of the store. base is the store
// sequence before that change; when the active generation does not represent
// it, everything is built again.
func (m *Manager) UpdateAndActivate(changed map[string]bool, base uint64) (GenerationRecord, error) {
	prep, err := m.PrepareUpdate(m.store.ListDocumentMetas(), changed, m.store.BodyLoader(), base, m.store.CurrentSequence())
	if err != nil {
		return GenerationRecord{}, err
	}
	return m.Activate(prep)
}

// RebuildAndActivateDocs builds a new Blue-Green generation from the provided document slice without re-reading bodies from disk.
func (m *Manager) RebuildAndActivateDocs(docs []domain.Document) (GenerationRecord, error) {
	return m.rebuildAndActivate(docs, nil)
}

func (m *Manager) rebuildAndActivate(docs []domain.Document, load index.LoadBody) (GenerationRecord, error) {
	prep, err := m.PrepareGeneration(docs, load, m.store.CurrentSequence())
	if err != nil {
		return GenerationRecord{}, err
	}
	return m.Activate(prep)
}

// PreparedGeneration is a built and saved generation that is not active yet.
type PreparedGeneration struct {
	snap  *index.Snapshot
	dir   string
	id    string
	epoch uint64
	seq   uint64
}

// PrepareGeneration builds docs into a new generation directory without
// activating it, so a caller can replace the document store in between and
// still back out (Discard) when that fails. seq is the store sequence the
// generation will represent once activated. load reads the bodies of documents
// that carry only metadata; it may be nil.
func (m *Manager) PrepareGeneration(docs []domain.Document, load index.LoadBody, seq uint64) (*PreparedGeneration, error) {
	return m.prepare(docs, nil, false, load, seq)
}

// PrepareUpdate is PrepareGeneration for a document set that differs from the
// one at store sequence base only in the changed documents and in documents
// that are gone. The other documents are not read or indexed again.
func (m *Manager) PrepareUpdate(docs []domain.Document, changed map[string]bool, load index.LoadBody, base, seq uint64) (*PreparedGeneration, error) {
	active, _ := m.ActiveGeneration()
	meta := m.idx.SnapshotMeta()
	same := active != "" && meta.GenerationID == active && meta.AppliedChangeSequence == base
	return m.prepare(docs, changed, same, load, seq)
}

func (m *Manager) prepare(docs []domain.Document, changed map[string]bool, update bool, load index.LoadBody, seq uint64) (*PreparedGeneration, error) {
	m.mu.Lock()
	nextEpoch := m.state.ActiveEpoch + 1
	m.mu.Unlock()
	genID := fmt.Sprintf("gen-%06d-%d-%d", nextEpoch, time.Now().UnixMilli(), m.prepSeq.Add(1))
	genDir := filepath.Join(m.root, genID)
	var snap *index.Snapshot
	var err error
	if update {
		snap, err = m.idx.BuildNext(genDir, genID, nextEpoch, seq, docs, changed, load)
	} else {
		snap, err = index.BuildSnapshotInDir(genDir, genID, nextEpoch, seq, m.engine, docs, load)
	}
	if err != nil {
		_ = os.RemoveAll(genDir)
		return nil, err
	}
	return &PreparedGeneration{snap: snap, dir: genDir, id: genID, epoch: nextEpoch, seq: seq}, nil
}

// Discard removes a prepared generation that will not be activated.
func (m *Manager) Discard(p *PreparedGeneration) {
	if p == nil {
		return
	}
	p.snap.Close()
	_ = os.RemoveAll(p.dir)
}

// Activate makes a prepared generation the active one.
func (m *Manager) Activate(p *PreparedGeneration) (GenerationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.epoch != m.state.ActiveEpoch+1 {
		m.Discard(p)
		return GenerationRecord{}, fmt.Errorf("generation %s is stale (active epoch moved to %d)", p.id, m.state.ActiveEpoch)
	}

	// Write the next state first and adopt it only once it is on disk, so a
	// failed write leaves the manager, the state file and the served
	// snapshot on the previous generation.
	now := time.Now().Unix()
	next := State{ActiveGeneration: p.id, ActiveEpoch: p.epoch, Generations: make(map[string]GenerationRecord, len(m.state.Generations)+1)}
	for id, rec := range m.state.Generations {
		next.Generations[id] = rec
	}
	if prev := m.state.ActiveGeneration; prev != "" {
		if rec, ok := next.Generations[prev]; ok {
			t := now
			rec.RetiredAtUnix = &t
			next.Generations[prev] = rec
		}
	}
	rec := GenerationRecord{
		GenerationID:    p.id,
		Epoch:           p.epoch,
		Sequence:        p.seq,
		SchemaVersion:   index.SchemaVersion,
		AnalyzerVersion: m.engine.Version(),
		CreatedAtUnix:   now,
	}
	next.Generations[p.id] = rec

	prevState := m.state
	m.state = next
	if err := m.saveStateLocked(); err != nil {
		m.state = prevState
		m.Discard(p)
		return GenerationRecord{}, err
	}
	m.idx.SwapSnapshot(p.snap)
	m.gcRetiredLocked(2)
	debug.FreeOSMemory()
	return rec, nil
}

// Rollback activates a previously prepared generation still present on disk.
func (m *Manager) Rollback(targetGenID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.state.Generations[targetGenID]
	if !ok {
		return domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("generation %q not found", targetGenID))
	}
	snap, err := index.LoadFromDir(filepath.Join(m.root, targetGenID), m.engine)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	if prev := m.state.ActiveGeneration; prev != "" && prev != targetGenID {
		if prevRec, exists := m.state.Generations[prev]; exists {
			t := now
			prevRec.RetiredAtUnix = &t
			m.state.Generations[prev] = prevRec
		}
	}
	rec.RetiredAtUnix = nil
	m.state.ActiveGeneration = targetGenID
	m.state.ActiveEpoch++
	m.state.Generations[targetGenID] = rec
	if err := m.saveStateLocked(); err != nil {
		return err
	}
	m.idx.SwapSnapshot(snap)
	return nil
}

// Close releases the active generation's mapping so its files can be removed.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.idx.Close()
}

func (m *Manager) gcRetiredLocked(keep int) {
	var retired []GenerationRecord
	for id, rec := range m.state.Generations {
		if id != m.state.ActiveGeneration && rec.RetiredAtUnix != nil {
			retired = append(retired, rec)
		}
	}
	if len(retired) <= keep {
		m.removeOrphanGenerationsLocked()
		return
	}
	// Several generations can retire within one second; the epoch orders them.
	slices.SortFunc(retired, func(a, b GenerationRecord) int {
		return cmp.Or(cmp.Compare(*a.RetiredAtUnix, *b.RetiredAtUnix), cmp.Compare(a.Epoch, b.Epoch))
	})
	for _, rec := range retired[:len(retired)-keep] {
		delete(m.state.Generations, rec.GenerationID)
	}
	_ = m.saveStateLocked()
	m.removeOrphanGenerationsLocked()
}

// removeOrphanGenerationsLocked deletes generation directories that no
// generation in the state uses, neither as its own nor for a segment. On Windows a directory whose segment is still mapped by
// an in-flight search cannot be removed yet; it stays an orphan and is retried
// here on the next rebuild and at startup, once its snapshot has been unmapped.
func (m *Manager) removeOrphanGenerationsLocked() {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return
	}
	used := make(map[string]bool)
	for id := range m.state.Generations {
		dirs, err := index.GenerationDirs(m.root, id)
		if err != nil {
			return // do not guess which segments an unreadable list names
		}
		for _, dir := range dirs {
			used[dir] = true
		}
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "gen-") || used[e.Name()] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(m.root, e.Name()))
	}
}

func (m *Manager) statePath() string {
	return filepath.Join(m.root, "generation_state.json")
}

func (m *Manager) saveStateLocked() error {
	stateBytes, err := json.Marshal(m.state)
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "marshal generation state", err)
	}
	env := stateEnvelope{
		Checksum: storage.SHA256Hex(stateBytes),
		State:    m.state,
	}
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "marshal generation envelope", err)
	}
	return storage.AtomicWrite(m.statePath(), raw)
}

func (m *Manager) loadState() (State, error) {
	raw, err := os.ReadFile(m.statePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return State{Generations: make(map[string]GenerationRecord)}, err
		}
		return State{}, domain.WrapError(domain.ErrKindIndex, "read generation_state.json", err)
	}
	var env stateEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return State{}, domain.WrapError(domain.ErrKindIndex, "decode generation_state.json", err)
	}
	stateBytes, err := json.Marshal(env.State)
	if err != nil {
		return State{}, err
	}
	if storage.SHA256Hex(stateBytes) != env.Checksum {
		return State{}, domain.NewError(domain.ErrKindIndex, "generation_state.json checksum mismatch")
	}
	if env.State.Generations == nil {
		env.State.Generations = make(map[string]GenerationRecord)
	}
	return env.State, nil
}
