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

## 2026-11-15 — D018 — Device usage indication: evidence model, probe, tray states

Issue #2: show device usage (green `Available` → yellow `Busy`) in the app UI and on the tray icon. Adopted:

- **Evidence model unchanged** (ARCHITECTURE §9): only operation results authoritatively prove `Busy`; the UI never claims `Idle`. EBUSY from V4Lens's own operations (preview open, profile/format capture steps) marks the device busy immediately and stickily until a later operation or probe disproves it. A successful capture-step application proves the lane was free.
- **Periodic usage probe** of the D013/D014-verified shape (revised by D019: opt-in only, lane-gated): a detached short-lived fd runs G_FMT, then S_FMT with the IDENTICAL just-read values — on drivers with streaming exclusivity (uvcvideo, verified in D013/D014) EBUSY means some fd is streaming. Implementation note (2026-11-17): the write-back echoes the RAW G_FMT struct byte-identically — routing it through the typed `PixFormat` view would S_FMT zeroed colorimetry (`colorspace`, `flags`, `ycbcr_enc`, `quantization`, `xfer_func`) over driver-set values, which is not a no-op. The probe never runs against V4Lens's own active or suspended stream, nor during an in-flight capture transaction, and MPLANE-only nodes are never probed (the probe's ioctl shape is single-planar). A probe seeing the node vanish (ENOENT/ENODEV) shows `Disconnected` until the scanner corroborates.
- **Probe interval** is a preference (`probe_interval_seconds`), default 2 s, offered in Preferences as 1/2/5/10/30 s (free values up to 300 s survive in the file and are preserved).
- **Statuses surfaced in UI** per PRODUCT_SPEC §3: green `Available`, primary-blue `Previewing` (V4Lens's own preview outranks probe results), amber `Busy` with the optional best-effort holder process name (`Busy · obs`), neutral `Disconnected`. The holder name comes from a `/proc/*/fd` → comm scan and is DIAGNOSTIC DISPLAY DETAIL ONLY — never a busy determinant, never shown in the tray.
- **Tray icon reflects the aggregate state**: any busy → amber, else any previewing → blue, else any device present → green, none present → the neutral themed mark. The state icons are static SVGs with explicit fills (a themed resource would re-tint the state color away); the neutral mark stays themed and re-tints on color-scheme changes (D016 behavior preserved).
- `app.PreviewState` remains reserved and unpublished: resolved statuses ride `DevicesChanged` (publishing a separate preview-state event was considered and rejected as redundant).

Revised by D019 (probe opt-in, lane gate, honest busy semantics) and D020 (holders became the explicit `Possibly in use` state; automatic probing on verified combinations with an opt-out).

## 2026-11-17 — D019 — Usage probing is opt-in; lane gate; honest busy semantics

Second review round of the usage-indication feature amended D018. S_FMT is a MUTATING ioctl on every driver: the kernel does not guarantee that writing the just-read format back is side-effect-free, and on drivers WITHOUT streaming exclusivity the probe's write-back would rewrite the device-global capture format even while another application streams. The verified "EBUSY while streaming, harmless otherwise" behavior is a uvcvideo/PW513 property (D013/D014), not a portable contract — D018's "otherwise a no-op that never disturbs an external stream" claim is withdrawn as a general statement. Adopted:

- **No unconditional probing.** Default busy detection uses only passive evidence: EBUSY from V4Lens's own operations (sticky `noteBusy`/`noteFree`), V4Lens's own preview lifecycle, and scanner presence. There is no portable non-mutating node probe — G_FMT and TRY_FMT both succeed while streaming (D013) — so no periodic node probing runs unless the user explicitly enables it (Preferences "Actively probe device usage", `probe_active`, default off; `probe_interval_seconds` governs its cadence once enabled).
- **Lane gate, per device.** While enabled, the probe runs under the device's own gate from `app.GateSet` (one `app.LaneGate` per stable device key), shared with that device's mutating capture-lane methods (`OpenStream`, `ConfigureDetached` — wrapped by `app.GateHandle`), so the probe's G_FMT→S_FMT sequence can never interleave with V4Lens's own stream setup or a detached capture transaction on the SAME device: before/after state checks alone cannot rule out an interleaving write-back reverting a just-negotiated format. Gates are per device, so one camera's lane activity (including a wedged one) never blocks another camera's probing, preview or applies. Teardown (STREAMOFF/munmap) is deliberately not gated — it writes no format state; a probe result overlapping a teardown is discarded by the post-probe evidence re-checks, which leaves a narrow documented window where a probe that saw V4Lens's own stream tear down completely within its duration could stick as false Busy until the next probe cycle or operation. Gate sections are pure device I/O and cannot deadlock.
- **Truthful semantics.** A free probe result may clear sticky Busy; a disabled or inconclusive probe never does — inability to prove usage is not proof of idleness. Without the probe, Busy recovers only when one of V4Lens's own operations proves the lane free.
- **Tray aggregation derives from the effective Status only** (clarifying D018's aggregate mapping): a device whose resolved status is Disconnected — scanner-absent, or probe-gone pending scanner corroboration — never turns the tray green; `Connected` alone is not the criterion.
- **Holder wording.** `/proc` holder names identify processes with the device OPEN, not necessarily the owner of the active stream: the status line reads `Busy · held open by <name> (best-effort)`, never presented as attribution of camera usage.

Hardware-specific limitations, recorded honestly: busy detection via the probe is verified only on uvcvideo (PW513, D013/D014); drivers that permit S_FMT while streaming make the probe read "free" (status falls back to operation evidence); drivers with other S_FMT side effects may be perturbed by the write-back — hence opt-in. A probe ioctl on wedged hardware can extend waits that sit behind the lane gate (including preview start and detached applies); a bounded-probe/shutdown design remains an open item.

Partially revised by D020 (2026-11-17): passive detection gained the explicit uncertain `Possibly in use` holder state (holders are no longer "never a determinant" — they are the sole input of that separate state, still never a confirmed-Busy determinant), and the probe now also runs AUTOMATICALLY on explicitly verified compatible combinations with an opt-out; strict opt-in remains for probing everything else.

## 2026-11-17 — D020 — Automatic usage indication: passive Possibly-in-use state; auto probing only on verified hardware

D019's strict probe opt-in left issue #2's core purpose unfulfilled out of the box: with defaults, external camera usage was invisible until a V4Lens operation happened to fail. Revised (product decision, owner-directed):

- **Passive holder evidence is a first-class, explicitly uncertain state.** The `/proc/*/fd` → comm scan now feeds status derivation: when one or more EXTERNAL processes hold the capture node open and no stronger evidence applies, the device shows the new `Possibly in use` state (yellow, domain `StatusPossibleUse`). This is deliberately NOT confirmed Busy: an open fd neither proves nor disproves streaming (idle apps, PipeWire graphs or lingering clients can hold fds indefinitely), and the state name carries that uncertainty. It must never be presented as a conflict. Per-device precedence: Disconnected > Previewing (V4Lens's own stream) > Busy (confirmed EBUSY evidence, sticky) > Possibly-in-use > Available. In the Busy line the names stay diagnostic detail (`Busy · held open by <names> (best-effort)`).
- **Automatic probing only on explicitly verified combinations.** The monitor's probe policy runs the D019-shaped lane-gated probe when (a) the user opted in to probing ALL devices (`probe_active`, default off — unchanged), or (b) the device matches the CLOSED verified list (`v4l.ProbeAutoCompatible`: currently ONLY AVerMedia PW513 over uvcvideo — the D013/D014-verified behavior; matched by QUERYCAP driver plus case-insensitive card substring) while the opt-out is unset. The verified result is NOT generalized to other drivers or to other uvcvideo devices; new entries require the same build-tag verification pass against the concrete hardware, recorded in this log. Driver/card come from QUERYCAP via the new optional `device.ChipInfoProvider` (non-mutating, safe on a busy node); a backend without it or a failed QUERYCAP yields empty values → never auto-probed. Unverified devices rely on passive indications only and are never probed automatically.
- **User-accessible opt-out.** `probe_known_compatible` (Preferences: "Auto-probe verified-compatible devices (known-safe list)", default ON). The preference is a `*bool` materialized by `Sanitized`, so config files predating the key load ENABLED (automatic indication is the point of issue #2) while the effective default stays visible in the saved file. Opting out also stops the periodic node open on verified devices (USB autosuspend/power consideration from D018 applies by default there).
- **Free probe results vs passive evidence.** A free probe proves the format lane writable — it does NOT disprove that a process holds the node open, so Possibly-in-use survives a free probe until the holder scan says otherwise. Probe EBUSY upgrades to confirmed Busy; ErrDisconnected clears the holder state with the node; inconclusive probes keep everything. Sticky Busy semantics unchanged: a disabled or inconclusive probe never clears them.
- **UI/tray aggregation** gains the state between Busy and Previewing: any Busy → amber; else any Possibly-in-use → yellow; else any Previewing → blue; else any Available → green; else the neutral mark. The main-window dot uses a dedicated theme color (`v4lensPossibleUse`, #e3b341 dark / #d4a72c light), distinct from Busy's warning amber, so the two evidence levels never read the same.

Known limitations, recorded honestly: the `/proc` scan sees only same-user processes (other users' `fd` directories are unreadable) and cannot see kernel-internal users, so its absence proves nothing; an idle-but-open process (PipeWire monitor clients, device managers) can show a benign Possibly-in-use indefinitely — that IS the accepted uncertainty of the state, not a defect to fix; rapid open/close cycles can bounce the status between cycles; MPLANE-only nodes get passive indications only (the probe's ioctl shape is single-planar). Per-device lane gates (D019) and immutable preview publication are untouched.
