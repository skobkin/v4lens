# Decision Log

## 2026-09-13 — D001 — Product identity

Use **V4Lens**. Repository/binary slug is `v4lens`; canonical Go module is `git.skobk.in/skobkin/v4lens`; Fyne application ID is `in.skobk.v4lens`.

## 2026-09-13 — D002 — Platform and toolkit

MVP is Linux-only, Go + Fyne 2.8.x, V4L2-first. Do not spend work on hypothetical cross-platform camera backends.

## 2026-09-13 — D003 — Main UI hierarchy

Device + Profile context stays visible above tabs. MVP tabs are `Image`, `PTZ`, `Format`, `Advanced`. `Advanced` starts as its own tab and can be reconsidered later without changing device/domain architecture.

## 2026-09-13 — D004 — Live numeric control UX

Integer controls use sliders plus exact numeric fields where sliders are useful. During drag, send newest live value at most roughly every 200 ms; final `OnChangeEnded` write is immediate.

## 2026-09-13 — D005 — Profiles

Profiles apply immediately when selected. Profiles include format + controls, are persisted per stable physical-device identity, and survive device absence. One default profile may be configured per physical device. Partial apply is expected behavior; do not roll back successful writes.

## 2026-09-13 — D006 — Preview

Preview is a separate window. During V4Lens-owned format reconfiguration, keep the last frame visible and overlay `Reconfiguring format…`. Mandatory MVP formats are MJPEG, YUYV/YUY2, UYVY, NV12, NV21 and I420. Unsupported preview FOURCC does not disable control.

## 2026-09-13 — D007 — Resident tray app

V4Lens is a resident tray application patterned after the author's other Fyne GUI tools. Multiple devices appear as separate tray submenus with profiles. Preview opens directly for one usable device and offers device choice when multiple are present.

## 2026-09-13 — D008 — Preferences / tray toggles

Use a separate Preferences window. `Start with system` and `Apply profile on start` are also exposed directly as tray checkboxes.

## 2026-09-13 — D009 — Desktop integration

MVP includes user autostart but not package-manager/AUR packaging. Future package-manager installation owns the visible launcher under `/usr/share/applications`; runtime autostart is a separate `$XDG_CONFIG_HOME/autostart/v4lens.desktop`. Do not create a user-visible runtime launcher under `$XDG_DATA_HOME/applications` that could shadow the package-owned launcher.

## 2026-09-13 — D010 — Logging

Logging/diagnostics are mandatory. File logs use XDG state storage (`$XDG_STATE_HOME`, default `~/.local/state`), not `~/.local/share`.

## 2026-09-13 — D011 — Post-MVP PTZ

Visual hardware PTZ in Preview is a mandatory product goal after MVP: drag controls real pan/tilt; mouse wheel controls real zoom where exposed by V4L2.

## 2026-09-13 — D012 — Non-goals

Do not plan or implement video recording, screenshots/capture-to-file, virtual camera, network remote control, plugin framework, cloud/profile synchronization or global hotkey support unless the product direction is explicitly changed later.

## 2026-09-13 — D013 — Phase 0 probe: decoder choice, go4vl scope, raw-ioctl struct discipline, fd ownership

Findings from the build-tagged Phase 0 probe against a real AVerMedia PW513 (uvcvideo, single-planar capture), 2026-09-13. Benchmarks: AMD Ryzen 9 5950X, 1080p frames captured from the device, `image.YCbCr` output, decode only (no blit).

**Decoder decision: pure-Go decoders for MVP; no libyuv, no Pion `pkg/frame` in the product build.**

| path (1920×1080) | time/frame | bytes/op | allocs/op | fps-equiv |
|---|---|---|---|---|
| pure-Go UYVY → YCbCr (422) | 2.35 ms | 4.15 MB | 2 | ≈425 |
| libyuv `UYVYToI420` (cgo) | 0.195 ms | 4.15 MB | 2 | ≈5100 |
| Pion `frame` UYVY (own cgo kernels) | 2.43 ms | 4.16 MB | 4 | ≈410 |
| pure-Go MJPEG (stdlib `image/jpeg`) | 20.9 ms | 3.15 MB | 7 | ≈48 |
| Pion MJPEG (also `image/jpeg` + DHT fixup) | 21.5 ms | 3.15 MB | 6 | ≈46 |
| pure-Go NV12 (synthetic padded) | 0.83 ms | 3.11 MB | 2 | ≈1200 |

Rationale: the advisory gate is "comfortably under ~33 ms/frame at 1080p"; every path passes, including MJPEG at ~21 ms against the ≤30 fps render ceiling (decode runs only while Preview is visible). Pion adds a dependency and cgo kernels yet is *slower* than the plain-Go kernel for packed YUV, and its MJPEG path is stdlib `image/jpeg` plus a DHT fixup — no gain. libyuv is 10.7× faster on raw YUV but raw-YUV conversion is not the bottleneck (MJPEG is), libyuv has no pkg-config file and no Alpine package (CI link problem), and MJPEG has no libyuv C entry point on this system anyway. The build-tagged cgo comparison adapter stays in `internal/probe` as evidence; revisit libyuv only if profiling on target hardware shows decode time mattering. Decoders output `*image.YCbCr` directly — no NRGBA conversion stage was added.

**go4vl v0.5.0 confirmed inadequate for the control tree.** `QueryAllExtControls` starts at `CTRL_CLASS_CODEC | NEXT_CTRL` and returned only the 9 camera-class entries — it **missed all 10 user-class controls** (brightness … backlight compensation). Its ext-control `Control` struct truncates int64 min/max/step/default to int32, and `SetControlValue` pre-queries and client-side rejects out-of-range values, defeating kernel clamping. Consequence (already in ARCHITECTURE): local `QUERY_EXT_CTRL` / `G_EXT_CTRLS` / `S_EXT_CTRLS` wrappers are the control path; go4vl is used only where the probe validated it (QUERYCAP, ENUM_FMT, frame sizes/intervals, MMAP streaming with `Frame.Release()`).

**Raw-ioctl struct discipline.** Go mirrors of `v4l2_query_ext_ctrl`, `v4l2_ext_control` (union at offset 12, no trailing pad), `v4l2_ext_controls`, `v4l2_format`, `v4l2_streamparm` are asserted at runtime against sizes **and decisive field offsets** computed from the in-tree headers via cgo (`offsetof`). This caught two real bugs: the probe's first control enumeration used a wrong `NEXT_CTRL` value (it is `0x80000000`, not the `GRABBED` bit — EINVAL otherwise), and a missing `elem_size` field (it precedes `elems`; sizes still matched 232, only offsets caught it). Flag bits verified against the real uapi: `DISABLED=0x1`, `GRABBED=0x2`, and this newer kernel reports `HAS_WHICH_MIN_MAX=0x1000` ("has-min-max" in v4l2-ctl) on all integer controls — the domain mapping must tolerate unknown flag bits. `NEXT_CTRL|NEXT_COMPOUND` (both, every iteration) enumerates 20 controls incl. both `CTRL_CLASS` pseudo-controls with faithful int64 metadata.

**Device facts (PW513/uvcvideo).** Raw capture format is UYVY (no YUYV): `S_FMT` with FOURCC=YUYV negotiated UYVY — `S_FMT` is a negotiation; the effective format must always be read back. MJPG reports `bytesperline=0` (compressed formats carry no stride); UYVY 1080p reports 3840 (tightly packed). Frame intervals are discrete lists per concrete format+size (e.g. 1080p: 1/60, 1/30, 1/15, 1/10; 4K: 1/15, 1/7, 1/3); `V4L2_CAP_TIMEPERFRAME` capability is set. Dependency pairs observed as `INACTIVE` flags: white-balance-temperature inactive while WB-auto is on; exposure-time-absolute inactive while auto-exposure is auto — the bounded-retry apply path covers exactly this.

**fd ownership / external owners.** While an fd was actively streaming (vb2 queue cycling), `S_FMT` from another fd returned **EBUSY** and the running stream was untouched; `TRY_FMT` still succeeded (validation is always available). With **no** stream active, `S_FMT` from any fd (including a short-lived one that then closed) mutated the device-global format — uvcvideo has no per-fd format isolation. This validates the plan: control fd stays panel-mode (`TRY_FMT` only), own-stream reconfiguration rides the stream fd, detached applies use a short-lived fd, and external-owner `EBUSY` is a real expected outcome to classify, not a guess.

**Decoder correctness discipline.** The libyuv cross-check exposed a pure-Go UYVY bug (Y read from the chroma byte phase — UYVY is `U Y0 V Y1`, a phase flip vs YUYV, not a chroma swap); after the fix the sampled |Y diff| on a real frame is 0. Synthetic planted-value phase tests (padded stride included) are now part of the probe and become mandatory golden tests for the Phase 5 decoders. Note the first YUYV-benchmarked capture negotiated UYVY — benchmark names say YUYV but the measured format is UYVY.

## 2026-09-14 — D014 — Phase 7 real-device verification: defects found & fixed, device quirks, live numbers

Findings from the Phase 7 verification pass (real-device suite under `-race` and
native, real-GUI scripted sequence, live-desktop lifecycle checks). Machine
identifiers are redacted here; the raw evidence lives in the test logs only.

**Defects found by verification and fixed (all covered by regression tests or
the integration suite):**

1. **Data race in `v4l.Stream.Stop`.** Stop closed the frame/error channels
   while the consume goroutine could still be sending (close-vs-send race,
   caught by `-race` against the live camera). Fix: sender-owned closure —
   `consume()` closes both channels when it exits; `Stop` cancels the context,
   stops/closes the device, and waits for consume. Never close a channel a
   goroutine may still send on.
2. **UI missed initial discovery.** The window subscribed to the bus after
   `app.Start()` had already published initial-discovery events (the scanner
   publishes only on later changes), leaving the UI at "No device" forever on
   quiet buses. Fix: start the application layer after the UI subscription
   exists, and pull the current device list once after subscribing
   (`MainWindow.Start`). Pull-after-subscribe is the general guard against
   lost-initial-event ordering bugs.
3. **Stale preview publications after suspend.** The render loop did not know
   its generation and could emit a superseded `Streaming` event after the
   `Frozen` event (observed as "resumed with the old format" in a test). Fix:
   renderLoop carries its generation and bails before publishing when
   superseded; consumers identify a resumed generation by layout.
4. **Main-window close quit the process** (acceptance deviation). Close now
   hides the window and releases streaming lanes; the process stays resident
   (tray Quit / SIGTERM exit). Verified live: Alt+F4 → process alive; second
   launch → activation accepted → window raised; Quit → single clean shutdown.

**Device quirks (PW513 / uvcvideo, this firmware):**

- `auto_exposure` advertises menu range 0..3 but **accepts only the two
  QUERYMENU-enumerated items** (0 = Auto, 2 = Shutter Priority); 1 and 3 return
  `EINVAL` even via `v4l2-ctl`. QUERYMENU-based expansion with hole tolerance
  (implemented in the backend) is therefore authoritative for UI choices —
  the advertised min/max range is not.
- `exposure_time_absolute` remains INACTIVE even in Shutter Priority on this
  firmware; the exposure pair cannot demonstrate an INACTIVE→active unlock
  here. The white-balance pair behaves classically (WB-auto off clears
  INACTIVE on WB-temperature) and is the scripted unlock case. INACTIVE
  controls reject writes with EACCES — restore sequences must order dependent
  writes before the gating control and tolerate INACTIVE-blocked restores.
- Live 1080p decode re-measurement (native, decode-only): MJPG ≈ 16.6 ms/frame,
  UYVY ≈ 2.2–2.3 ms/frame, zero decode errors — consistent with D013 and well
  inside the ~33 ms render budget. Under the race detector the same paths slow
  10–30×, so wall-time gates in tests are asserted only in native runs
  (`raceEnabled` build-tag constants).
- External-owner behavior re-confirmed in the scripted suite: while an external
  `v4l2-ctl --stream-mmap` ran, both a detached reconfigure and our own stream
  open returned EBUSY, and the external stream finished undisturbed.

## 2026-09-14 — D015 — Main-window tab order

The main-window tabs are ordered `PTZ, Image, Advanced, Format`. This amends
the illustrative ordering in D003 after the owner's manual testing of the
finished MVP: Image sits directly next to Advanced so related tuning groups
(white balance lives in Advanced) are one tab away, with PTZ adjacent to
Image. The UI concept image's `Image, PTZ, Format, Advanced` ordering is
deliberately not followed.

## 2026-10-18 — D016 — App identity and desktop integration on Wayland

Fyne 2.8's GLFW driver compiles both X11 and Wayland backends and selects
one at runtime (`XDG_SESSION_TYPE`), so a plain `go build` runs as a native
Wayland client on Wayland sessions. Wayland has no per-window icon
property: the compositor resolves window/taskbar icons from the desktop
entry whose ID matches the window's app_id. Consequences, adopted:

- The Fyne app ID is fixed to `in.skobk.in.v4lens` (via
  `app.NewWithID`) instead of Fyne's per-launch
  `missing-id-<timestamp>`; it is both the Wayland app_id and the
  D-Bus notification identity.
- `packaging/` ships `in.skobk.in.v4lens.desktop` plus an icon-theme
  entry (accent-colored camera mark) and a `install-user.sh` for
  per-user installation. Without it, Wayland sessions show the generic
  window icon; the X11 path needs no installation (`_NET_WM_ICON` is set
  in-process).
- The tray icon is published as a themed resource (recolored to the
  active color-scheme variant's foreground, re-applied on scheme
  changes), because the raw brand mark is black and disappears on dark
  panels.

## 2026-10-18 — D017 — Release publishing: GoReleaser to Forgejo Releases on tags

Releases are published by Woodpecker on tag pushes only (unprefixed tags,
e.g. `0.1.0`), via GoReleaser running in `goreleaser/goreleaser-cross`
(the image's major tracks the bundled Go toolchain, currently 1.27) into
the same Forgejo instance, using the Gitea-compatible API and a Woodpecker
`GITEA_TOKEN` repository secret. The pattern matches the owner's other
Go+Fyne projects (aimon, qBtRemoteGo). Adopted specifics:

- Linux-only archives (`tar.gz`, amd64) — the MVP is Linux-only; unlike
  the references there is no Windows/mingw target.
- Release archives contain the `packaging/` desktop-entry set (desktop
  file, icon-theme entry, `install-user.sh`) in addition to the binary:
  without it native-Wayland sessions show the generic window icon (D016).
- Release notes are GoReleaser's generated changelog excluding
  non-user-facing commit types: build, chore, ci, docs, refactor, style,
  test — plus any `(ci)`-scoped type. CI automation fixes and repository
  chores must not appear in release descriptions.
- The pipeline clones with full history (needed for tag-to-tag changelog
  generation); the plain `build` step runs on push/PR only, tag events
  build and publish exclusively through GoReleaser.

Prerequisite on the CI side: the `GITEA_TOKEN` Woodpecker secret must
exist for this repository (Forgejo token, as in aimon/qBtRemoteGo).

## 2026-12-06 — D018 — Preview window lifecycle on close

- Closing the Preview window (system close button) ends that preview
  session; the next `Preview` action opens a fresh window. A closed
  window is never reused or merely focused.
- Closing the main window (hide-to-tray) already stops every preview
  stream; the Preview window is now closed with it rather than left on
  screen showing a stopped stream. Quit does the same.

## 2026-12-06 — D019 — Device usage indication: passive evidence only, no active probing

Issue #2: show device usage in the app UI and on the tray icon. During review this feature went through three drafts that all centered on an active node probe; the probe was removed before merge (owner decision, 2026-12-06), so this entry records the final design and why the probe was rejected.

**Rejected: active usage probe.** V4L2 has no portable non-mutating way to learn that another process is streaming: `G_FMT` and `TRY_FMT` both succeed while a stream runs (D013). The only signal found was `S_FMT` answering EBUSY while another fd streams — a property of uvcvideo verified on exactly one device (AVerMedia PW513, D013/D014). `S_FMT` is a mutating ioctl: on drivers without streaming exclusivity, writing the just-read format back can rewrite the device-global format under an external streamer, which conflicts with the rule never to interfere with a stream owned by another application. Making the probe acceptable required a per-device lane gate (serializing it against our own stream setup and detached capture transactions), a closed driver/card allow-list fed by QUERYCAP, two preferences plus an interval, and suppression for our own streams, in-flight transactions, MPLANE nodes and teardown races — and a false-Busy window remained. The payoff was confirmed Busy on one device only. That complexity was judged not worth it. Revisit only if a non-mutating signal appears or a concrete requirement for confirmed external-busy detection arises; any future probe must again be limited to explicitly verified hardware and recorded here.

**Adopted.**

- **Evidence model unchanged** (ARCHITECTURE §9): only operation results authoritatively prove `Busy`; the UI never claims `Idle`.
- **Per-device status precedence:** Disconnected > Previewing > Busy > Possibly in use > Available.
  - `Previewing` — V4Lens's own preview stream (live, or suspended for reconfiguration).
  - `Busy` — EBUSY from one of V4Lens's own operations (preview open, profile/format capture steps). It is sticky: only a later own operation that proves the capture lane free (a successful capture step or a successful preview open) clears it, or the device reappearing. Monitor cycles and a vanished holder never clear it — inability to prove usage is not proof of idleness.
  - `Possibly in use` — one or more EXTERNAL processes hold the capture node open per a best-effort `/proc/*/fd` → comm scan, and no stronger evidence applies. This is deliberately NOT confirmed Busy: an open fd neither proves nor disproves streaming, and the state name carries that uncertainty. It is never presented as a conflict. A free lane does not clear it; only the holder scan does.
  - Holder names are display detail: `Busy · held open by <names> (best-effort)` / `Possibly in use · held open by <names> (best-effort)`. They identify processes with the node open, not necessarily the owner of an active stream.
- **Status monitor:** a 2 s cycle (a constant, not a preference) refreshes the holder scan. It performs no device I/O. Publishing is diff-based against the last published view set, with a 15 s heartbeat that heals a `DevicesChanged` dropped by subscriber backlog; fresh busy evidence and a stopped preview nudge it.
- **UI colors:** green `Available`, primary-blue `Previewing`, amber `Busy`, yellow `Possibly in use` (dedicated theme color `v4lensPossibleUse`, #e3b341 dark / #d4a72c light — distinct from Busy's amber so the two evidence levels never read the same), neutral `Disconnected`.
- **Tray icon** reflects the aggregate effective status: any Busy → amber, else any Possibly-in-use → yellow, else any Previewing → blue, else any Available → green, none → the neutral mark. A device whose resolved status is Disconnected never turns the tray green. The state icons are static SVGs with explicit fills (a themed resource would re-tint the state color away); the neutral mark stays themed and re-tints on color-scheme changes (D016 behavior preserved).
- **Preview publication (independent of usage indication, same branch):** the preview pipeline publishes immutable snapshot copies instead of reusing a 3-slot ring (the UI may rasterize a published image arbitrarily late, so refilling published memory could show torn frames), and drops frames superseded within one render window before decoding them. Memory stays bounded.

**Known limitations, recorded honestly:** the `/proc` scan sees only same-user processes (other users' `fd` directories are unreadable) and cannot see kernel-internal users, so its absence proves nothing; an idle-but-open process (PipeWire monitor clients, device managers) can show a benign Possibly-in-use indefinitely — that IS the accepted uncertainty of the state, not a defect to fix; rapid open/close cycles can bounce the status between cycles; a Busy caused by a transient external owner lingers until one of V4Lens's own operations succeeds.

## 2026-12-06 — D020 — Update checks and self-update

The first outbound network request of the app: a release check against the Forgejo releases feed of `git.skobk.in/skobkin/v4lens` (the instance that hosts the releases, D017), implemented with `github.com/skobkin/go4updates` v0.2.0. This refines the MVP non-goal "network/remote-control server" (`MVP_SCOPE.md`): an outbound release check is neither a server nor cloud/profile sync (D012), and the non-goals stand unchanged.

- **Privacy:** the releases feed is the only outbound request the app makes on its own; installing an update downloads the release archive and `checksums.txt`, and only on the user's request. It carries no device, profile or usage data.
- **When:** checks are on by default, once at startup and then every 12 h. The preference is `check_for_updates` in `config.yaml` with a Preferences toggle ("Check for updates automatically"). Dev builds (`dev` version) never check automatically. A manual "Check for updates…" is always available from the tray and the overflow menu, regardless of the preference and build.
- **What:** stable releases only; prereleases are ignored.
- **Presentation:** when the main window is hidden, one desktop notification per version is sent and the tray item becomes "Update available: X…"; the window is never forced open. When the window is visible, the release dialog opens directly.
- **Self-update** from the release dialog:
  - the downloaded archive is verified by SHA-256 against the release `checksums.txt`;
  - the previous binary is kept as `<exe>.go4updates.old` and retired on the next start;
  - Quit is refused while an install runs;
  - "Restart" relaunches the new binary only after the single-instance lock has been released;
  - the `no_selfupdate` build tag compiles self-update out for package-manager builds (the dialog then shows the update but does not install it).
- **Release contract:** the Linux amd64 archive name `v4lens_<ver>_linux_amd64.tar.gz` (D017) must keep matching go4updates' asset matcher; renaming the archive would silently disable in-app updates.

**Rejected.**

- **Opt-in checks:** privacy-by-default was considered, but a release check that nobody enables means users never learn about fixes; the request carries no personal data and is trivially disabled, so on-by-default was chosen (owner decision).
- **Revealing the main window automatically** when an update is found: a resident tray app must not pop windows up unprompted; the notification plus tray item is enough.

## 2026-12-29 — D021 — Outcome of the full app review: profiles, controls and preview recovery

A review of the whole application led to these product-level decisions (owner decisions where marked; the rest was approved with the plan).

- **Profile names are free text** (owner decision), shown exactly as typed after trimming. They must not be empty, contain control characters or be longer than 100 characters. File-safe names keep their plain file name; all others get a file-safe form plus a short hash. Existing files keep working without migration, and a file is only ever opened or deleted for the exact name stored in it or listed for it. Replacing a profile with Save As needs confirmation; Rename never replaces one.
- **Inactive controls are not failures** (owner decision). An apply tries every control. One that still fails and is inactive afterwards is skipped, does not make the result partial and never makes the profile modified. The footer reports the number of skipped controls.
- **Automatic applies never open a dialog.** Problems with an apply at startup or reconnect go to the footer, plus a notification while the window is hidden. Otherwise an unstable cable could pile up dialogs. Applies started by the user keep the dialog, or a notification while the window is hidden.
- **The profile selector follows the device.** It shows the profile last applied or selected for that device, whatever started the apply. Selecting a profile of a disconnected device applies nothing.
- **Save with unreadable values** stores what could be read, keeps previously saved entries for the rest and names them. A profile saved while the capture format cannot be read keeps its old capture section, or has none.
- **Gain and automatic gain belong to Image → Exposure**, as in the concept image; pan and tilt speed belong to PTZ. White balance stays in Advanced (D015).
- **Preview recovers by hand only.** `Try again` or `Preview` restarts a preview that ended in an error, a busy device or an unsupported format. There is no automatic retry and no restart when a camera returns, so V4Lens never competes with another application for the device.
- **Preferences:** the log level applies immediately; logging to a file needs a restart. `Start with system` has one source of truth, the autostart entry.

**Rejected.** Migrating profile files to the new naming: unnecessary, since old files remain valid, and risky for hand-made ones. Hiding or refusing to save inactive controls: they are legitimate settings that become active with another mode.
