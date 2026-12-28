package profile

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func named(name string, brightness int64) *Profile {
	return &Profile{Name: name, Controls: []ControlSetting{
		{ID: 1, Value: domain.NewIntValue(1, domain.TypeInteger, brightness)},
	}}
}

// plant writes a profile file as an earlier version or a user would have.
func plant(t *testing.T, s *Store, file, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Join(s.Root(), "k"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(s.Root(), "k", file), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantList(t *testing.T, s *Store, want ...string) {
	t.Helper()

	got, err := s.List("k")
	if err != nil {
		t.Fatal(err)
	}

	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Fatalf("List = %q, want %q", got, want)
	}
}

func wantBrightness(t *testing.T, s *Store, name string, want int64) {
	t.Helper()

	p, err := s.Load("k", name)
	if err != nil {
		t.Fatalf("load %q: %v", name, err)
	}

	if got := p.Controls[0].Value.Int; got != want {
		t.Fatalf("load %q: brightness %d, want %d", name, got, want)
	}
}

func TestStoreKeepsNamesAsTyped(t *testing.T) {
	s := NewStore(t.TempDir(), nil)
	names := []string{"Video calls", "Video-calls", "Видеозвонки", "Звонки", "a/b", "..", strings.Repeat("я", 100), strings.Repeat("a", 90)}

	for i, n := range names {
		if err := s.Save("k", named(n, int64(i))); err != nil {
			t.Fatalf("save %q: %v", n, err)
		}
	}

	wantList(t, s, slices.Clone(names)...)

	for i, n := range names {
		wantBrightness(t, s, n, int64(i))

		f, err := fileName(n)
		if err != nil {
			t.Fatal(err)
		}

		if base := strings.TrimSuffix(f, ".yaml"); slugOf(base) != base {
			t.Errorf("file name %q for %q is not itself safe", f, n)
		}
	}

	// A safe name keeps the file it always had.
	if f, _ := fileName("Video-calls"); f != "Video-calls.yaml" {
		t.Fatalf("safe name file = %q", f)
	}
}

func TestStoreNeverConfusesSimilarNames(t *testing.T) {
	s := NewStore(t.TempDir(), nil)

	if err := s.Save("k", named("Video-calls", 1)); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Load("k", "Video calls"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load = %v, want not found", err)
	}

	if err := s.Delete("k", "Video calls"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Delete = %v, want not found", err)
	}

	if s.Exists("k", "Video calls") {
		t.Fatal("Video calls reported as existing")
	}

	if err := s.Save("k", named("Video calls", 2)); err != nil {
		t.Fatal(err)
	}

	wantBrightness(t, s, "Video-calls", 1)
	wantBrightness(t, s, "Video calls", 2)

	if err := s.Delete("k", "Video calls"); err != nil {
		t.Fatal(err)
	}

	wantList(t, s, "Video-calls")
}

func TestStoreOldFilesWithDashesAndDots(t *testing.T) {
	const controls = "\ncontrols:\n  - {id: 1, type: integer, int: 7}\n"

	for _, tc := range []struct{ file, stored, listed string }{
		{"foo.yaml", "-foo", "foo"},
		{"bar.yaml", "bar.", "bar"},
		// A long name truncated to a file ending in a dash.
		{strings.Repeat("a", 63) + "-.yaml", strings.Repeat("a", 63) + "-tail", strings.Repeat("a", 63) + "-"},
		{".x-.yaml", ".x-", ".x-"},
	} {
		s := NewStore(t.TempDir(), nil)
		plant(t, s, tc.file, "name: \""+tc.stored+"\""+controls)

		wantList(t, s, tc.listed)
		wantBrightness(t, s, tc.listed, 7)
		wantBrightness(t, s, tc.stored, 7)

		// Saving under the listed name rewrites that file.
		if err := s.Save("k", named(tc.listed, 8)); err != nil {
			t.Fatalf("%s: save: %v", tc.file, err)
		}

		wantList(t, s, tc.listed)
		wantBrightness(t, s, tc.listed, 8)

		if err := s.Delete("k", tc.listed); err != nil {
			t.Fatalf("%s: delete: %v", tc.file, err)
		}

		wantList(t, s)
	}
}

func TestStoreRename(t *testing.T) {
	s := NewStore(t.TempDir(), nil)

	for i, n := range []string{"foo", "other"} {
		if err := s.Save("k", named(n, int64(i))); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.Rename("k", "foo", "foo."); err != nil {
		t.Fatal(err)
	}

	wantList(t, s, "foo.", "other")
	wantBrightness(t, s, "foo.", 0)

	if err := s.Rename("k", "foo.", "other"); !errors.Is(err, ErrExists) {
		t.Fatalf("rename onto existing = %v, want ErrExists", err)
	}

	wantBrightness(t, s, "other", 1)
	wantBrightness(t, s, "foo.", 0)

	if err := s.Rename("k", "foo.", "foo."); err != nil {
		t.Fatal(err)
	}

	wantList(t, s, "foo.", "other")

	if err := s.Rename("k", "other", " bad"); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("rename to invalid = %v", err)
	}

	// Renaming an old file to the name it is listed under rewrites it.
	plant(t, s, "old.yaml", "name: -old\ncontrols:\n  - {id: 1, type: integer, int: 3}\n")

	if err := s.Rename("k", "old", "old"); err != nil {
		t.Fatal(err)
	}

	wantList(t, s, "foo.", "old", "other")
}

func TestValidateName(t *testing.T) {
	for _, n := range []string{"", " x", "x ", "a\nb", "a\x00b", strings.Repeat("a", 101)} {
		if err := ValidateName(n); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidateName(%q) = %v", n, err)
		}

		if err := NewStore(t.TempDir(), nil).Save("k", named(n, 0)); err == nil {
			t.Errorf("Save(%q) accepted", n)
		}
	}

	for _, n := range []string{"x", "Video calls", "Видео", "///", strings.Repeat("я", 100)} {
		if err := ValidateName(n); err != nil {
			t.Errorf("ValidateName(%q) = %v", n, err)
		}
	}
}

func TestStoreListsUnreadableAndChangedFiles(t *testing.T) {
	s := NewStore(t.TempDir(), nil)
	plant(t, s, "broken.yaml", "name: [unclosed")
	wantList(t, s, "broken")

	if err := s.Delete("k", "broken"); err != nil {
		t.Fatal(err)
	}

	if err := s.Save("k", named("Desk top", 0)); err != nil {
		t.Fatal(err)
	}

	wantList(t, s, "Desk top")

	// An outside edit is noticed despite the name cache.
	f, _ := fileName("Desk top")
	plant(t, s, f, "name: something else entirely\n")
	wantList(t, s, strings.TrimSuffix(f, ".yaml"))
}
