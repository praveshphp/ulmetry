package logs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Positions remembers how far each file (and each container's log stream)
// has been read, so a restarted agent neither re-sends nor skips lines.
// It is saved as JSON every few seconds and on shutdown.
type Positions struct {
	path string

	mu     sync.Mutex
	Files  map[string]FilePos `json:"files"`
	Docker map[string]int64   `json:"docker"` // container ID → last timestamp (ns)
	dirty  bool
}

// FilePos identifies a file (by inode, so a rotated file isn't mistaken
// for the new one) and the byte offset read so far.
type FilePos struct {
	ID     uint64 `json:"id"`
	Offset int64  `json:"offset"`
}

// LoadPositions reads path; a missing or corrupt file starts empty.
func LoadPositions(path string) *Positions {
	p := &Positions{path: path, Files: map[string]FilePos{}, Docker: map[string]int64{}}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, p) // a corrupt file just means starting fresh
		if p.Files == nil {
			p.Files = map[string]FilePos{}
		}
		if p.Docker == nil {
			p.Docker = map[string]int64{}
		}
	}
	return p
}

func (p *Positions) file(path string) (FilePos, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fp, ok := p.Files[path]
	return fp, ok
}

func (p *Positions) setFile(path string, fp FilePos) {
	p.mu.Lock()
	if p.Files[path] != fp {
		p.Files[path] = fp
		p.dirty = true
	}
	p.mu.Unlock()
}

func (p *Positions) container(id string) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.Docker[id]
}

func (p *Positions) setContainer(id string, ts int64) {
	p.mu.Lock()
	if ts > p.Docker[id] {
		p.Docker[id] = ts
		p.dirty = true
	}
	p.mu.Unlock()
}

// Save writes the positions if anything changed (temp file + rename, so a
// crash never leaves a half-written file).
func (p *Positions) Save() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.dirty || p.path == "" {
		return nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o750); err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	if err := os.Rename(tmp, p.path); err != nil {
		return err
	}
	p.dirty = false
	return nil
}
