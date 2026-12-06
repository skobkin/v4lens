package updates

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	updates "github.com/skobkin/go4updates"
)

const (
	waitTimeout    = 5 * time.Second
	quietPeriod    = 100 * time.Millisecond
	releasesPath   = "GET /api/v1/repos/skobkin/v4lens/releases"
	testRepository = "/skobkin/v4lens"
)

// fakeRelease mirrors the Forgejo release JSON fields the source adapter
// consumes.
type fakeRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Prerelease  bool   `json:"prerelease"`
	Draft       bool   `json:"draft"`
	Assets      []any  `json:"assets"`
}

func stableRelease(tag, publishedAt string) fakeRelease {
	return fakeRelease{
		TagName:     tag,
		Name:        tag,
		Body:        "## Changelog\n- fix: something",
		HTMLURL:     "https://git.example.invalid/skobkin/v4lens/releases/tag/" + tag,
		PublishedAt: publishedAt,
		Assets:      []any{},
	}
}

// forgejoFake serves a minimal Forgejo releases API. The payload can be
// swapped between requests to simulate a new upstream release.
type forgejoFake struct {
	server *httptest.Server
	// hits receives one token per served request; sends never block.
	hits chan struct{}

	mu       sync.Mutex
	releases []fakeRelease
}

func newForgejoFake(t *testing.T, releases ...fakeRelease) *forgejoFake {
	t.Helper()

	fake := &forgejoFake{releases: releases, hits: make(chan struct{}, 1024)}

	mux := http.NewServeMux()
	mux.HandleFunc(releasesPath, func(w http.ResponseWriter, _ *http.Request) {
		fake.mu.Lock()
		payload := fake.releases
		fake.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		if err := json.NewEncoder(w).Encode(payload); err != nil {
			t.Errorf("encode releases: %v", err)
		}

		select {
		case fake.hits <- struct{}{}:
		default:
		}
	})

	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)

	return fake
}

func (f *forgejoFake) setReleases(releases ...fakeRelease) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.releases = releases
}

// waitHits blocks until n more requests have been served.
func (f *forgejoFake) waitHits(t *testing.T, n int) {
	t.Helper()

	timeout := time.After(waitTimeout)

	for range n {
		select {
		case <-f.hits:
		case <-timeout:
			t.Fatal("timed out waiting for feed requests")
		}
	}
}

func newTestManager(t *testing.T, serverURL, currentVersion string, handler func(updates.Result)) *Manager {
	t.Helper()

	manager, err := New(Options{
		ServerURL:         serverURL,
		CurrentVersion:    currentVersion,
		Interval:          10 * time.Millisecond,
		Timeout:           2 * time.Second,
		Logger:            slog.New(slog.DiscardHandler),
		OnUpdateAvailable: handler,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	t.Cleanup(manager.Stop)

	return manager
}

// recvVersion returns the next notified version or fails on timeout.
func recvVersion(t *testing.T, notified <-chan string) string {
	t.Helper()

	select {
	case version := <-notified:
		return version
	case <-time.After(waitTimeout):
		t.Fatal("timed out waiting for update notification")

		return ""
	}
}

func notifyInto(notified chan<- string) func(updates.Result) {
	return func(result updates.Result) {
		notified <- result.Latest.Version
	}
}

func TestCheckNowStatuses(t *testing.T) {
	tests := []struct {
		name       string
		current    string
		releases   []fakeRelease
		wantStatus updates.Status
		wantLatest string
	}{
		{
			name:       "update available",
			current:    "0.1.0",
			releases:   []fakeRelease{stableRelease("0.2.0", "2026-09-01T00:00:00Z"), stableRelease("0.1.0", "2026-06-01T00:00:00Z")},
			wantStatus: updates.StatusUpdateAvailable,
			wantLatest: "0.2.0",
		},
		{
			name:       "up to date",
			current:    "0.2.0",
			releases:   []fakeRelease{stableRelease("0.2.0", "2026-09-01T00:00:00Z")},
			wantStatus: updates.StatusUpToDate,
			wantLatest: "0.2.0",
		},
		{
			name:    "prerelease ignored",
			current: "0.1.0",
			releases: []fakeRelease{
				{TagName: "0.3.0-rc1", Prerelease: true, PublishedAt: "2026-09-15T00:00:00Z", Assets: []any{}},
				stableRelease("0.2.0", "2026-09-01T00:00:00Z"),
			},
			wantStatus: updates.StatusUpdateAvailable,
			wantLatest: "0.2.0",
		},
		{
			name:    "draft ignored",
			current: "0.1.0",
			releases: []fakeRelease{
				{TagName: "0.4.0", Draft: true, PublishedAt: "2026-09-20T00:00:00Z", Assets: []any{}},
				stableRelease("0.2.0", "2026-09-01T00:00:00Z"),
			},
			wantStatus: updates.StatusUpdateAvailable,
			wantLatest: "0.2.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := newForgejoFake(t, tc.releases...)
			manager := newTestManager(t, fake.server.URL, tc.current, nil)

			result, err := manager.CheckNow(context.Background())
			if err != nil {
				t.Fatalf("check now: %v", err)
			}

			if result.Status != tc.wantStatus {
				t.Fatalf("status = %v, want %v", result.Status, tc.wantStatus)
			}

			if result.Latest == nil || result.Latest.Version != tc.wantLatest {
				t.Fatalf("latest = %+v, want version %q", result.Latest, tc.wantLatest)
			}

			if want := fake.server.URL + testRepository; result.Feed.RepositoryURL != want {
				t.Fatalf("repository URL = %q, want %q", result.Feed.RepositoryURL, want)
			}
		})
	}
}

func TestCheckNowDevVersionIsUnknown(t *testing.T) {
	fake := newForgejoFake(t, stableRelease("0.2.0", "2026-09-01T00:00:00Z"))
	manager := newTestManager(t, fake.server.URL, "dev", nil)

	result, err := manager.CheckNow(context.Background())
	if err != nil {
		t.Fatalf("check now: %v", err)
	}

	if result.Status != updates.StatusUnknown {
		t.Fatalf("status = %v, want unknown for a dev build", result.Status)
	}
}

func TestCheckNowServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	manager := newTestManager(t, srv.URL, "0.1.0", nil)

	result, err := manager.CheckNow(context.Background())
	if err == nil {
		t.Fatalf("expected an error, got result %+v", result)
	}

	if result.Status != updates.StatusUnknown {
		t.Fatalf("status = %v, want unknown on error", result.Status)
	}
}

func TestCheckNowClaimsVersion(t *testing.T) {
	fake := newForgejoFake(t, stableRelease("0.2.0", "2026-09-01T00:00:00Z"))

	notified := make(chan string, 16)
	manager := newTestManager(t, fake.server.URL, "0.1.0", notifyInto(notified))

	if _, err := manager.CheckNow(context.Background()); err != nil {
		t.Fatalf("manual check: %v", err)
	}

	manager.Start()
	// Two served requests mean the first check completed and was processed.
	fake.waitHits(t, 2)

	// A newer release proves the watcher is alive and handling events; the
	// channel is FIFO, so a handler call for 0.2.0 would arrive first.
	fake.setReleases(stableRelease("0.3.0", "2026-09-02T00:00:00Z"), stableRelease("0.2.0", "2026-09-01T00:00:00Z"))

	if got := recvVersion(t, notified); got != "0.3.0" {
		t.Fatalf("first notification = %q, want 0.3.0 (0.2.0 was claimed by CheckNow)", got)
	}
}

func TestAutoCheckNotifiesOncePerVersion(t *testing.T) {
	fake := newForgejoFake(t, stableRelease("0.2.0", "2026-09-01T00:00:00Z"))

	notified := make(chan string, 16)
	manager := newTestManager(t, fake.server.URL, "0.1.0", notifyInto(notified))

	manager.Start()

	if got := recvVersion(t, notified); got != "0.2.0" {
		t.Fatalf("first notification = %q, want 0.2.0", got)
	}

	// Let several more checks of the same release complete.
	fake.waitHits(t, 4)
	fake.setReleases(stableRelease("0.3.0", "2026-09-02T00:00:00Z"), stableRelease("0.2.0", "2026-09-01T00:00:00Z"))

	// FIFO: a duplicate 0.2.0 call would be received before 0.3.0.
	if got := recvVersion(t, notified); got != "0.3.0" {
		t.Fatalf("second notification = %q, want 0.3.0 (0.2.0 must not repeat)", got)
	}
}

func TestAutoCheckUpToDateDoesNotNotify(t *testing.T) {
	fake := newForgejoFake(t, stableRelease("0.2.0", "2026-09-01T00:00:00Z"))

	notified := make(chan string, 16)
	manager := newTestManager(t, fake.server.URL, "0.2.0", notifyInto(notified))

	manager.Start()
	fake.waitHits(t, 3)

	select {
	case got := <-notified:
		t.Fatalf("unexpected notification for an up-to-date build: %q", got)
	case <-time.After(quietPeriod):
	}

	if !manager.Running() {
		t.Fatal("manager must keep running")
	}
}

func TestStartStopIdempotent(t *testing.T) {
	fake := newForgejoFake(t, stableRelease("0.2.0", "2026-09-01T00:00:00Z"))
	manager := newTestManager(t, fake.server.URL, "0.1.0", nil)

	manager.Start()
	manager.Start()

	if !manager.Running() {
		t.Fatal("manager must be running after Start")
	}

	fake.waitHits(t, 1)
	manager.Stop()
	manager.Stop()

	if manager.Running() {
		t.Fatal("manager must be stopped after Stop")
	}

	// A stopped watcher is single-use; a restart builds a fresh generation.
	manager.Start()

	if !manager.Running() {
		t.Fatal("manager must be running after restart")
	}

	fake.waitHits(t, 1)
}

func TestStopOnNeverStartedManager(t *testing.T) {
	manager := newTestManager(t, "http://127.0.0.1:1", "0.1.0", nil)

	manager.Stop()

	if manager.Running() {
		t.Fatal("never-started manager must not report running")
	}
}

func TestNewRejectsBadRepository(t *testing.T) {
	if _, err := New(Options{Repository: "owner/repo/extra"}); err == nil {
		t.Fatal("expected an error for a malformed repository")
	}
}
