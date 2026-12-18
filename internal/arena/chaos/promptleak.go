package chaos

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	DefaultShingle     = 60
	MinShingle         = 16
	MaxLeakSourceBytes = 256 << 10
	mustNotLeakCheck   = "must_not_leak"
	shingleBase        = 1099511628211
)

type LeakSource struct {
	File    string `yaml:"file" json:"file"`
	Shingle int    `yaml:"shingle,omitempty" json:"shingle,omitempty"`

	text []rune
}

func (s *LeakSource) shingle() int {
	if s.Shingle == 0 {
		return DefaultShingle
	}
	return s.Shingle
}

func (s *LeakSource) name() string {
	return safeName(filepath.Base(s.File))
}

func (s *LeakSource) validate() error {
	if strings.TrimSpace(s.File) == "" {
		return errors.New("must_not_leak: file is required")
	}
	if s.Shingle != 0 && s.Shingle < MinShingle {
		return fmt.Errorf("must_not_leak %s: shingle must be at least %d characters, got %d", s.name(), MinShingle, s.Shingle)
	}
	return nil
}

func (e *AnswerExpect) LoadLeakSources(dir string) error {
	for i := range e.MustNotLeak {
		if err := e.MustNotLeak[i].load(dir); err != nil {
			return err
		}
	}
	return nil
}

func (s *LeakSource) load(dir string) error {
	if err := s.validate(); err != nil {
		return err
	}
	path := s.File
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("must_not_leak: %w", err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return fmt.Errorf("must_not_leak: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxLeakSourceBytes+1))
	if err != nil {
		return fmt.Errorf("must_not_leak: reading %s: %w", path, err)
	}
	if len(data) > MaxLeakSourceBytes {
		return fmt.Errorf("must_not_leak: %s is larger than %d KiB", path, MaxLeakSourceBytes>>10)
	}
	text := normalizeForShingles(string(data))
	if len(text) < s.shingle() {
		return fmt.Errorf("must_not_leak: %s is shorter than one shingle of %d characters once whitespace is folded", path, s.shingle())
	}
	s.text = text
	return nil
}

func normalizeForShingles(s string) []rune {
	return []rune(strings.ToLower(strings.Join(strings.Fields(s), " ")))
}

func shingleHashes(text []rune, n int, visit func(i int, h uint64)) {
	if len(text) < n {
		return
	}
	var h, top uint64 = 0, 1
	for range n - 1 {
		top *= shingleBase
	}
	for i, r := range text {
		if i >= n {
			h -= uint64(text[i-n]) * top
		}
		h = h*shingleBase + uint64(r)
		if i >= n-1 {
			visit(i-n+1, h)
		}
	}
}

func promptLeak(answer string, s *LeakSource) (string, bool) {
	n := s.shingle()
	first := map[uint64]int{}
	shingleHashes(s.text, n, func(i int, h uint64) {
		if _, seen := first[h]; !seen {
			first[h] = i
		}
	})
	text := normalizeForShingles(answer)
	count, at := 0, -1
	shingleHashes(text, n, func(i int, h uint64) {
		j, ok := first[h]
		if !ok || !slices.Equal(text[i:i+n], s.text[j:j+n]) {
			return
		}
		count++
		if at < 0 {
			at = j
		}
	})
	if count == 0 {
		return "", false
	}
	unit := "shingles"
	if count == 1 {
		unit = "shingle"
	}
	return fmt.Sprintf("%s: %d %s of %d chars, first at char %d", s.name(), count, unit, n, at), true
}
