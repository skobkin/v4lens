package profile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"git.skobk.in/skobkin/v4lens/internal/platform"
)

// Store manages per-device profile files under
// $XDG_CONFIG_HOME/v4lens/profiles/<device-key>/<profile-name>.yaml
// (ARCHITECTURE §4). Profiles are never removed merely because their device
// is disconnected; writes are atomic with restrictive permissions.
type Store struct {
	root string
	log  *slog.Logger

	// mu guards names, the cache behind storedName: the tray lists profiles
	// on every device event.
	mu    sync.Mutex
	names map[string]cachedName
}

type cachedName struct {
	name    string
	modTime time.Time
	size    int64
}

// NewStore builds a store rooted at root (platform.Dirs.ProfilesRoot()).
func NewStore(root string, log *slog.Logger) *Store {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	return &Store{root: root, log: log, names: map[string]cachedName{}}
}

// Root returns the store root directory.
func (s *Store) Root() string {
	return s.root
}

// ErrExists is returned when a rename would replace another profile.
var ErrExists = errors.New("profile already exists")

// ErrInvalidName is wrapped by every rejection of a profile name.
var ErrInvalidName = errors.New("invalid profile name")

const (
	// maxNameRunes bounds what a user can type as a profile name.
	maxNameRunes = 100
	// maxSlugLen bounds a file name without its extension.
	maxSlugLen = 64
	// hashedPrefix names the files of names with no ASCII letters to keep.
	hashedPrefix = "profile"
	ext          = ".yaml"
)

// ValidateName reports whether name is acceptable for a new profile.
func ValidateName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("%w: it is empty", ErrInvalidName)
	case name != strings.TrimSpace(name):
		return fmt.Errorf("%w: it starts or ends with a space", ErrInvalidName)
	case !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl):
		return fmt.Errorf("%w: it contains control characters", ErrInvalidName)
	case utf8.RuneCountInString(name) > maxNameRunes:
		return fmt.Errorf("%w: it is longer than %d characters", ErrInvalidName, maxNameRunes)
	}

	return nil
}

// nameRE keeps profile file names filesystem-safe and deterministic.
var nameRE = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// slugOf reduces a name to its file-safe form, which may be empty.
func slugOf(name string) string {
	slug := nameRE.ReplaceAllString(strings.TrimSpace(name), "-")
	slug = strings.Trim(slug, "-.")

	if len(slug) > maxSlugLen {
		slug = slug[:maxSlugLen]
	}

	return slug
}

// fileName maps a profile name to its file name. A name that is file-safe
// as it stands is used directly; any other one gets a hash of the full name,
// so that different names never share a file.
func fileName(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("%w: it is empty", ErrInvalidName)
	}

	slug := slugOf(name)
	if slug == name {
		return slug + ext, nil
	}

	sum := sha256.Sum256([]byte(name))
	suffix := "-" + hex.EncodeToString(sum[:4])

	if slug == "" {
		slug = hashedPrefix
	}

	if limit := maxSlugLen - len(suffix); len(slug) > limit {
		slug = strings.TrimRight(slug[:limit], "-.")
	}

	return slug + suffix + ext, nil
}

func (s *Store) deviceDir(key string) string {
	return filepath.Join(s.root, key)
}

// Path returns the file path a profile of this name is created at.
func (s *Store) Path(key, name string) (string, error) {
	f, err := fileName(name)
	if err != nil {
		return "", err
	}

	return filepath.Join(s.deviceDir(key), f), nil
}

// ownPath returns the file that belongs to name alone: the one at Path, or
// the file the profile is listed under by its base name. found is false when
// neither exists, and path is then where to create it.
func (s *Store) ownPath(key, name string) (path string, found bool, err error) {
	path, err = s.Path(key, name)
	if err != nil {
		return "", false, err
	}

	if fileExists(path) {
		return path, true, nil
	}

	if !strings.ContainsAny(name, "/\x00") {
		if literal := filepath.Join(s.deviceDir(key), name+ext); fileExists(literal) {
			return literal, true, nil
		}
	}

	return path, false, nil
}

// find is ownPath plus the file an earlier version derived from name, which
// is taken only when the name stored in it is exactly this one.
func (s *Store) find(key, name string) (path string, found bool, err error) {
	path, found, err = s.ownPath(key, name)
	if err != nil || found {
		return path, found, err
	}

	if slug := slugOf(name); slug != "" && slug != name {
		old := filepath.Join(s.deviceDir(key), slug+ext)
		if info, serr := os.Stat(old); serr == nil && s.storedName(old, info) == name {
			return old, true, nil
		}
	}

	return path, false, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

// Exists reports whether a profile of this name is stored.
func (s *Store) Exists(key, name string) bool {
	_, found, err := s.find(key, name)

	return err == nil && found
}

// Replaces reports whether saving name would overwrite a stored profile.
func (s *Store) Replaces(key, name string) bool {
	_, found, err := s.ownPath(key, name)

	return err == nil && found
}

// SameProfile reports whether both names lead to one stored file.
func (s *Store) SameProfile(key, a, b string) bool {
	pa, foundA, errA := s.find(key, a)
	pb, foundB, errB := s.find(key, b)

	return errA == nil && errB == nil && foundA && foundB && pa == pb
}

// storedName returns the name recorded inside a profile file, "" when it
// cannot be read. Results are cached until the file's time or size change.
func (s *Store) storedName(path string, info fs.FileInfo) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if c, ok := s.names[path]; ok && c.modTime.Equal(info.ModTime()) && c.size == info.Size() {
		return c.name
	}

	var in struct {
		Name string `yaml:"name"`
	}

	data, err := os.ReadFile(path) //nolint:gosec // path built from the store root owned here
	if err == nil {
		err = yaml.Unmarshal(data, &in)
	}

	if err != nil {
		s.log.Debug("profile name unreadable", "path", path, "err", err)

		in.Name = ""
	}

	s.names[path] = cachedName{name: in.Name, modTime: info.ModTime(), size: info.Size()}

	return in.Name
}

func (s *Store) forget(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.names, path)
}

// List returns the profile names for one device, sorted. A profile is listed
// under its stored name when that name leads back to its file, and under the
// file's base name otherwise, so every file can be loaded and deleted. A
// missing device directory yields an empty list, not an error.
func (s *Store) List(key string) ([]string, error) {
	entries, err := os.ReadDir(s.deviceDir(key))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}

		return nil, fmt.Errorf("list profiles: %w", err)
	}

	out := make([]string, 0, len(entries))

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ext) {
			continue
		}

		name := strings.TrimSuffix(e.Name(), ext)

		if info, err := e.Info(); err == nil {
			stored := s.storedName(filepath.Join(s.deviceDir(key), e.Name()), info)
			if f, err := fileName(stored); err == nil && f == e.Name() {
				name = stored
			}
		}

		out = append(out, name)
	}

	slices.Sort(out)

	return slices.Compact(out), nil
}

// Load reads one profile.
func (s *Store) Load(key, name string) (*Profile, error) {
	p, _, err := s.load(key, name)

	return p, err
}

func (s *Store) load(key, name string) (*Profile, string, error) {
	path, _, err := s.find(key, name)
	if err != nil {
		return nil, "", err
	}

	data, err := os.ReadFile(path) //nolint:gosec // path built from the store root owned here
	if err != nil {
		return nil, "", fmt.Errorf("load profile %q: %w", name, err)
	}

	var in profileYAML

	if err := yaml.Unmarshal(data, &in); err != nil {
		return nil, "", fmt.Errorf("parse profile %q: %w", name, err)
	}

	p, err := profileFromYAML(in)
	if err != nil {
		return nil, "", fmt.Errorf("profile %q: %w", name, err)
	}

	if p.Name == "" {
		p.Name = name
	}

	return p, path, nil
}

// Save writes the profile atomically (temp file + rename) with 0600
// permissions, replacing an existing profile of the same name.
func (s *Store) Save(key string, p *Profile) error {
	path, found, err := s.ownPath(key, p.Name)
	if err != nil {
		return err
	}

	// Files that predate the rules stay writable under their listed name.
	if !found {
		if err := ValidateName(p.Name); err != nil {
			return err
		}
	}

	if err := s.write(path, p); err != nil {
		return err
	}

	s.log.Debug("profile saved", "device", key, "profile", p.Name)

	return nil
}

func (s *Store) write(path string, p *Profile) error {
	p.SchemaVersion = SchemaVersion

	data, err := yaml.Marshal(profileToYAML(p))
	if err != nil {
		return fmt.Errorf("encode profile %q: %w", p.Name, err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create profile dir: %w", err)
	}

	defer s.forget(path)

	if err := platform.WriteFileAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("save profile %q: %w", p.Name, err)
	}

	return nil
}

// Delete removes one profile file.
func (s *Store) Delete(key, name string) error {
	path, _, err := s.find(key, name)
	if err != nil {
		return err
	}

	defer s.forget(path)

	if err := os.Remove(path); err != nil {
		return fmt.Errorf("delete profile %q: %w", name, err)
	}

	return nil
}

// Rename rewrites the profile under the new name (keeping content and
// stored name consistent) and removes the old file. It never replaces
// another profile.
func (s *Store) Rename(key, oldName, newName string) error {
	p, from, err := s.load(key, oldName)
	if err != nil {
		return err
	}

	if err := ValidateName(newName); err != nil {
		return err
	}

	to, _, err := s.ownPath(key, newName)
	if err != nil {
		return err
	}

	if other, found, err := s.find(key, newName); err != nil {
		return err
	} else if found && other != from {
		return fmt.Errorf("rename to %q: %w", newName, ErrExists)
	}

	p.Name = newName

	if err := s.write(to, p); err != nil {
		return err
	}

	if to == from {
		return nil
	}

	defer s.forget(from)

	if err := os.Remove(from); err != nil {
		return fmt.Errorf("remove profile %q: %w", oldName, err)
	}

	return nil
}
