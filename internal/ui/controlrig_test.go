package ui

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/device/fakebackend"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/platform"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

const (
	idBright = 0x00980900
	idWBAuto = 0x0098090c
	idWBTemp = 0x0098091a
	idPanRel = 0x009a0904
	idRO     = 0x01990921
)

// controlRig is the main window over the real app layer and fake cameras.
// UI dispatches are queued and run on the test goroutine by until.
type controlRig struct {
	t         *testing.T
	a         *app.App
	m         *MainWindow
	store     *profile.Store
	q         chan func()
	sys       string
	cams      []*rigCam
	roots     device.Roots
	unplugged []*atomic.Bool
	// log holds the app layer's log.
	log *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.String()
}

// rigCam is one fake camera whose writes can be held back.
type rigCam struct {
	*fakebackend.Backend

	mu      sync.Mutex
	gate    chan struct{}
	started []uint32
	written []domain.ControlValue
	// readGate holds a read of the brightness after it was made, readHeld
	// being closed once one waits there; readDelay slows every read.
	readGate, readHeld chan struct{}
	readDelay          time.Duration
	enums              int
	// volatileInactive reports inactive controls as volatile too, as a
	// driver with an automatic mode does.
	volatileInactive bool
	// enumErr and formatErr fail the two halves of a snapshot.
	enumErr, formatErr error
	// refused is a brightness the driver rejects.
	refused int64
}

func (c *rigCam) WriteControl(ctx context.Context, id uint32, v domain.ControlValue) (domain.WriteResult, error) {
	c.mu.Lock()
	gate, refused := c.gate, c.refused
	c.started = append(c.started, id)
	c.written = append(c.written, v)
	c.mu.Unlock()

	if gate != nil {
		<-gate
	}

	if id == idBright && refused != 0 && v.Int == refused {
		return domain.WriteResult{}, errInjected
	}

	return c.Backend.WriteControl(ctx, id, v)
}

func (c *rigCam) ReadControls(ctx context.Context, ids []uint32) ([]domain.ControlValue, error) {
	values, err := c.Backend.ReadControls(ctx, ids)

	c.mu.Lock()
	gate, held, delay := c.readGate, c.readHeld, c.readDelay

	if gate != nil && slices.Contains(ids, idBright) {
		c.readGate = nil
	} else {
		gate = nil
	}

	c.mu.Unlock()

	time.Sleep(delay)

	if gate != nil {
		close(held)
		<-gate
	}

	return values, err
}

func (c *rigCam) EnumerateControls(ctx context.Context) ([]domain.ControlDescriptor, error) {
	c.mu.Lock()
	c.enums++
	volatile, enumErr := c.volatileInactive, c.enumErr
	c.mu.Unlock()

	if enumErr != nil {
		return nil, enumErr
	}

	descs, err := c.Backend.EnumerateControls(ctx)

	for i := range descs {
		if volatile && descs[i].CurFlags.Has(domain.FlagInactive) {
			descs[i].Flags |= domain.FlagVolatile | domain.FlagInactive
			descs[i].CurFlags |= domain.FlagVolatile
		}
	}

	return descs, err
}

func (c *rigCam) enumerations() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.enums
}

func (c *rigCam) ActiveCaptureConfig(ctx context.Context) (domain.CaptureConfig, error) {
	c.mu.Lock()
	err := c.formatErr
	c.mu.Unlock()

	if err != nil {
		return domain.CaptureConfig{}, err
	}

	return c.Backend.ActiveCaptureConfig(ctx)
}

func (c *rigCam) failReads(enumErr, formatErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.enumErr, c.formatErr = enumErr, formatErr
}

// holdRead blocks the next read of the brightness, after the value was taken.
func (c *rigCam) holdRead(t *testing.T) (held <-chan struct{}, release func()) {
	gate, reached := make(chan struct{}), make(chan struct{})

	c.mu.Lock()
	c.readGate, c.readHeld = gate, reached
	c.mu.Unlock()

	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)

	return reached, release
}

func (c *rigCam) setReadDelay(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.readDelay = d
}

// values lists the values of id that reached the driver.
func (c *rigCam) values(id uint32) []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	var out []int64

	for i, w := range c.started {
		if w == id {
			out = append(out, c.written[i].Int)
		}
	}

	return out
}

// hold blocks writes until the returned function is called.
func (c *rigCam) hold(t *testing.T) (release func()) {
	gate := make(chan struct{})

	c.mu.Lock()
	c.gate = gate
	c.mu.Unlock()

	release = sync.OnceFunc(func() {
		c.mu.Lock()
		c.gate = nil
		c.mu.Unlock()

		close(gate)
	})
	t.Cleanup(release)

	return release
}

// writes counts the writes of id that reached the driver.
func (c *rigCam) writes(id uint32) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	n := 0

	for _, w := range c.started {
		if w == id {
			n++
		}
	}

	return n
}

func (c *rigCam) value(id uint32) int64 {
	s, _ := c.FindControl(id)

	return s.Value
}

func rigCamera(name string) fakebackend.Options {
	return fakebackend.Options{
		Node: "/dev/fake", Card: name, Caps: domain.CaptureCaps{SinglePlanar: true},
		Controls: []fakebackend.ControlSpec{
			{ID: idBright, Name: "Brightness", Type: domain.TypeInteger, Min: 0, Max: 100, Value: 50},
			{ID: idWBAuto, Name: "White Balance, Automatic", Type: domain.TypeBoolean, Max: 1, Value: 1, Flags: domain.FlagUpdate},
			{ID: idWBTemp, Name: "White Balance Temperature", Type: domain.TypeInteger, Min: 2800, Max: 6500, Step: 10, Value: 4600, DependsOn: idWBAuto},
			{ID: idPanRel, Name: "Pan, Relative", Type: domain.TypeButton},
			{ID: idRO, Name: "Firmware temp", Type: domain.TypeInteger, Min: 0, Max: 100, Value: 42, Flags: domain.FlagReadOnly},
		},
		Formats: []fakebackend.FormatSpec{{
			FourCC: "UYVY",
			Sizes:  []domain.FrameSize{{Width: 1280, Height: 720}},
			Intervals: map[string][]domain.IntervalCap{
				"1280x720": {{Min: domain.FrameInterval{Num: 1, Den: 30}}},
			},
		}},
		Inputs:       []domain.InputInfo{{Index: 0, Name: "Camera 1"}},
		Active:       domain.CaptureConfig{FourCC: "UYVY", Width: 1280, Height: 720},
		TimePerFrame: true,
	}
}

func newControlRig(t *testing.T, cams ...fakebackend.Options) *controlRig {
	t.Helper()

	return newControlRigWith(t, nil, cams...)
}

// newControlRigWith runs beforeStart before discovery, with the key of the
// first camera.
func newControlRigWith(t *testing.T, beforeStart func(r *controlRig, key string), cams ...fakebackend.Options) *controlRig {
	t.Helper()

	fa := test.NewApp()
	root := t.TempDir()
	r := &controlRig{t: t, q: make(chan func(), 4096), sys: filepath.Join(root, "class"), log: &syncBuffer{}}

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}

	cards := map[string]string{}
	nodes := map[string]*rigCam{}
	gone := map[string]*atomic.Bool{}

	for i, opts := range cams {
		n := fmt.Sprintf("video%d", i)
		dev := filepath.Join(root, "devices", fmt.Sprintf("cam%d", i))
		must(os.MkdirAll(dev, 0o750))
		must(os.MkdirAll(filepath.Join(r.sys, n), 0o750))

		for k, v := range map[string]string{"idVendor": "0000", "idProduct": "0001", "serial": fmt.Sprintf("TEST-%d", i)} {
			must(os.WriteFile(filepath.Join(dev, k), []byte(v), 0o600))
		}

		must(os.Symlink(dev, filepath.Join(r.sys, n, "device")))

		node := filepath.Join(root, "dev", n)
		cam := &rigCam{Backend: fakebackend.New(opts)}
		cards[node], nodes[node] = opts.Card, cam
		r.cams = append(r.cams, cam)

		gone[node] = &atomic.Bool{}
		r.unplugged = append(r.unplugged, gone[node])
	}

	cfg := config.NewStore(filepath.Join(root, "config.yaml"))
	r.store = profile.NewStore(filepath.Join(root, "profiles"), nil)

	roots := device.Roots{
		SysClassV4L: r.sys,
		DevDir:      filepath.Join(root, "dev"),
		CheckNode:   func(string, string) bool { return true },
		Classify: func(n string) (device.NodeClass, error) {
			if gone[n].Load() {
				return device.NodeClass{}, os.ErrNotExist
			}

			return device.NodeClass{Card: cards[n], SinglePlanar: true}, nil
		},
	}

	a, err := app.New(app.Options{
		Config:       cfg,
		Profiles:     r.store,
		ScanInterval: 10 * time.Millisecond,
		Log:          slog.New(slog.NewTextHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		OpenBackend: func(id domain.DeviceIdentity) (device.Handle, error) {
			return nodes[id.CaptureEndpoint().Node], nil
		},
		Roots: roots,
	})
	must(err)

	r.a, r.roots = a, roots
	r.m = NewMainWindow(fa, a, platform.ForTest(func(string) string { return root }, 1234), discardLogger())
	r.m.Dispatch = func(fn func()) { r.q <- fn }
	r.m.windowHidden = false
	r.m.format.Dispatch = r.m.Dispatch
	r.m.Start()

	if beforeStart != nil {
		identities, err := device.Discover(roots, discardLogger())
		must(err)
		beforeStart(r, identities[0].Key)
	}

	reads := countReads(t, a)

	a.Start()

	t.Cleanup(func() {
		r.m.stopCoalescer()
		r.m.stopMessageTimer()
		a.Stop()
	})

	r.until("the cameras are listed", func() bool { return len(r.m.devices) == len(cams) })

	// Which camera appeared first, and was picked, varies.
	if r.m.selected != r.keyOf(0) {
		r.m.selectDevice(r.keyOf(0))
	}

	r.until("the first device is shown", func() bool { return r.m.snap != nil && r.m.fmtSnap != nil })
	// Connecting and selecting both read the camera; a test that starts before
	// both results are in can have the later one overwrite what it sets up.
	r.until("the start-up reads arrive", func() bool {
		n, last := reads(r.keyOf(0))

		return n >= 2 && r.m.readSeq >= last
	})
	r.drain(50 * time.Millisecond)

	return r
}

// countReads follows the control reads of each camera: how many were
// published, and the number of the latest.
func countReads(t *testing.T, a *app.App) func(key string) (int, uint64) {
	t.Helper()

	events, unsubscribe := a.Bus().Subscribe()
	t.Cleanup(unsubscribe)

	var mu sync.Mutex

	count, latest := map[string]int{}, map[string]uint64{}
	note := func(key string, seq uint64) {
		mu.Lock()
		defer mu.Unlock()

		count[key]++
		latest[key] = max(latest[key], seq)
	}

	go func() {
		for ev := range events {
			switch e := ev.(type) {
			case app.ControlsSnapshot:
				note(e.Key, e.Seq)
			case app.SnapshotFailed:
				if e.Part == app.SnapshotControls {
					note(e.Key, e.Seq)
				}
			}
		}
	}()

	return func(key string) (int, uint64) {
		mu.Lock()
		defer mu.Unlock()

		return count[key], latest[key]
	}
}

// until runs queued UI work until cond holds.
func (r *controlRig) until(what string, cond func() bool) {
	r.t.Helper()

	deadline := time.After(10 * time.Second)

	for !cond() {
		select {
		case fn := <-r.q:
			fn()
		case <-time.After(time.Millisecond):
		case <-deadline:
			r.t.Fatalf("timed out waiting until %s", what)
		}
	}
}

// drain runs queued UI work for a while, for asserting that nothing happens.
func (r *controlRig) drain(d time.Duration) {
	end := time.After(d)

	for {
		select {
		case fn := <-r.q:
			fn()
		case <-end:
			return
		}
	}
}

// settle waits until the control writes and the refresh they owe are done,
// then lets the results arrive. Assert what must have happened with until.
func (r *controlRig) settle() {
	r.t.Helper()
	r.until("writes settle", func() bool {
		return r.m.coalescer == nil || r.m.coalescer.Idle()
	})
	r.drain(50 * time.Millisecond)
}

// watch runs queued UI work until cond holds, checking after each piece.
func (r *controlRig) watch(what string, check func(), cond func() bool) {
	r.t.Helper()

	deadline := time.After(10 * time.Second)

	for !cond() {
		select {
		case fn := <-r.q:
			fn()
			check()
		case <-time.After(time.Millisecond):
		case <-deadline:
			r.t.Fatalf("timed out waiting until %s", what)
		}
	}
}

// keyOf returns the device key of the i-th rig camera (they are sorted by key).
func (r *controlRig) keyOf(i int) string {
	return r.m.devices[i].Identity.Key
}

func (r *controlRig) renderer(id uint32) ControlRenderer {
	for _, p := range []*ControlPanel{r.m.imageP, r.m.ptzP, r.m.advP} {
		if x := p.Renderer(id); x != nil {
			return x
		}
	}

	return nil
}

func (r *controlRig) slider(id uint32) *widget.Slider {
	r.t.Helper()

	x := r.renderer(id)
	if x == nil {
		r.t.Fatalf("no control 0x%08x", id)
	}

	return find[*widget.Slider](x.Object())
}

func (r *controlRig) wbAuto() *widget.Check {
	return find[*widget.Check](r.renderer(idWBAuto).Object())
}

// drag moves a slider the way a finished drag does.
func drag(s *widget.Slider, v float64) {
	s.OnChanged(v)
	s.Value = v
	s.OnChangeEnded(v)
}

// unplug takes the i-th camera away. Removing its sysfs files would let a scan
// find half of it, so its node stops answering instead, which a scan sees
// either way or not at all.
func (r *controlRig) unplug(i int) {
	r.unplugged[i].Store(true)
}

func footerHas(r *controlRig, parts ...string) bool {
	return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(r.m.footerMsg.Text, p) })
}
