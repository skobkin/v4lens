# V4Lens UI / UX Specification

## 1. Visual authority

The approved concept image is:

`assets/v4lens-ui-concept.png`

It demonstrates hierarchy and interaction intent. It intentionally resembles feasible Fyne controls rather than a bespoke rendered design. Do not chase exact generated-image pixels. Prefer standard Fyne widgets and layouts unless a small custom presentation widget is clearly justified.

## 2. Main window structure

The content begins immediately below the normal window title bar. Do not waste vertical space on a large product logo/name/subtitle block.

Persistent top context area:

```text
Camera/Device  [ AVerMedia PW513 ▼ ]  ● Available
Profile        [ Video calls      ▼ ]  ★ Default       [Save] [Preview] [⋮]
```

Exact one-row/two-row wrapping may adapt to window width, but both device and profile context remain visible while switching tabs.

The device status indicator uses the truthful vocabulary of PRODUCT_SPEC §3:

- green `Available` — present and controllable;
- primary-blue `Previewing` — V4Lens itself owns an active preview;
- amber `Busy`, optionally `Busy · held open by <process> (best-effort)` — one of V4Lens's own operations got a busy result; the suffix lists the processes with the device open — a best-effort diagnostic that does not attribute the active stream (an open fd is not proof of streaming);
- yellow `Possibly in use`, optionally `Possibly in use · held open by <process> (best-effort)` — one or more external processes hold the device node open; explicitly uncertain passive evidence, never a confirmed conflict (D019). Its color is distinct from Busy's amber so the two evidence levels never read the same;
- neutral `Disconnected`.

A long status text is shortened so that it never widens the window; clicking it shows the full text. Cameras with the same name are told apart by a number (`Desk Cam`, `Desk Cam (2)`) in the selector, the tray, dialogs and notifications.

While a device is disconnected its controls stay visible but disabled, as do Save, Preview and Apply. Its profiles can still be selected, renamed and deleted; selecting one then applies nothing, and the footer says so.

Without a usable camera the tabs are replaced by a short explanation: `No camera found`, or, for a camera that exists but cannot be opened, its name, the reason and how to fix it.

Below it:

```text
Image | PTZ | Format | Advanced
```

`Format` is the approved user-facing term. Do not use a standalone `Capture` tab label because it can imply recording.

## 3. Image tab

Known controls should be semantically grouped, for example:

- Exposure (including gain and automatic gain, D021)
- Image
- White Balance
- Focus / Lens (when present)
- additional well-understood image groups as supported by the device

Integer controls that benefit from a slider use:

```text
Brightness    ─────────●──────────────  [ 6 ]
```

The numeric field is editable and linked bidirectionally to the slider.

Rules:

- validate against min/max/step;
- normalize off-step input to the nearest valid value or to the device-reported result;
- read back the effective value when needed;
- while dragging, issue at most approximately one write every 200 ms, always preferring the newest pending value;
- `OnChangeEnded` writes the final value immediately even if the throttle interval has not elapsed;
- entry commit occurs on Enter and/or focus loss;
- do not queue every intermediate drag position.

Boolean controls use standard checks. Enumerated controls use standard selects. Buttons remain buttons. Read-only values are displayed but not editable.

If a control exists but becomes `INACTIVE`, `GRABBED` or otherwise unavailable because another control changed, keep it visible but disabled where possible. Refresh control descriptors after writes that can change control availability. The row says why it is disabled. A value that could not be read is shown as `—`, never as a made-up number.

## 4. PTZ tab

PTZ is deliberately separate from image tuning.

Typical controls:

- Pan absolute
- Tilt absolute
- Zoom absolute
- Pan speed
- Tilt speed
- device-specific PTZ/reset controls when safely representable

Use the same slider + exact-value grammar for numeric PTZ values.

If a device has no PTZ controls, show a concise empty state rather than an empty generic form.

### Mandatory post-MVP direction

The Preview window should later become a direct hardware-PTZ surface:

- drag image → pan/tilt;
- mouse wheel → zoom;
- optional reset/center interaction only where supported by hardware controls.

This must drive real V4L2 PTZ controls, not merely crop/translate the preview image.

## 5. Format tab

Format changes are staged, not written live on every dropdown selection.

Fields:

- Input
- Pixel format / FOURCC
- Resolution
- Frame rate

Selections are capability-dependent. Do not let the user casually construct combinations the device never reported as supported.

Preferred dependency flow:

```text
Pixel format → valid resolutions → valid frame rates
```

Input selection may change the entire capability set and should refresh downstream choices.

Free-form `Width`/`Height` fields appear only for devices that report free-form sizes, and an exact frame-rate field only for devices that report a range of rates. The rate can be typed as `30`, `29.97` or `1/30`.

Show current active format separately from staged values when they differ.

Actions:

- `Apply format settings`
- `Revert` / restore current active values

Changing format may make the current profile dirty.

## 6. Advanced tab

`Advanced` is a separate MVP tab.

Purpose:

- controls known to V4L2 but not assigned to a curated semantic group;
- vendor controls;
- uncommon control classes;
- diagnostic presentation of controls that cannot be safely edited.

Do not make `Advanced` a single unstructured dump. Group by reported V4L2 control class and preserve useful driver names/order where possible.

Unknown simple boolean/integer/menu/string controls should use generic safe widgets. Unsupported compound controls must be explicitly marked unsupported rather than omitted silently.

## 7. Profile interaction

The top Profile select changes the active profile and applies it immediately. It always shows the profile last applied or selected for the current device, including one applied from the tray or at startup.

Profile names are free text and are shown exactly as typed (D021). `Save As…` asks before replacing a profile; `Rename…` refuses a name that is taken.

Menu/overflow actions should provide at least:

- Save
- Save As…
- Rename…
- Set as default, or Clear default when it already is
- Delete…
- Manage profiles… if/when a dedicated management window is useful

The overflow menu also carries the non-profile actions Preferences… and Check for updates… (D020), so the update check is reachable even when no tray is available.

The current profile is visibly dirty when actual relevant device state differs from its saved content. Example footer:

```text
★ Video calls *                         ! Camera settings differ from saved profile
  Profile modified
```

`Save` stores the effective/current state rather than merely the user's unconfirmed intended values. A value that cannot be read keeps its previously saved entry, if there is one, and the footer names it. Save waits for the changes made before it; if one of them did not reach the camera, nothing is saved and the user is told why.

Controls that are inactive on the device never make a profile modified, and an apply skips them without counting as a failure; the footer reports how many were skipped.

Footer messages never hide the modified warning. A message goes away after a few seconds or with the next action; an error stays until the next action or a newer error.

A problem with an apply the user started opens a dialog, or sends a notification when the window is hidden. A problem with an automatic apply (startup, reconnect) never opens a dialog: it is shown in the footer, and as a notification when the window is hidden.

## 8. Preview window

Preview is a separate normal window.

Bottom status should show compact useful information such as:

```text
● Previewing · MJPG · 1920×1080 · 60 fps
```

The UI rendering cadence should normally be capped around 30 FPS even when capture runs faster. Stale frames are dropped.

When V4Lens temporarily stops its own preview to apply format settings:

- keep the Preview window open;
- retain the last successfully displayed frame;
- display a translucent status overlay such as `Reconfiguring format…`;
- remove the overlay and continue rendering after restart;
- on failure, replace/augment it with a concise error state while preserving controls in the main window.

Unsupported preview FOURCC:

- do not block controls or profiles;
- Preview states `Preview unavailable for <FOURCC>`.

A preview that stopped on an error, a busy device or an unsupported format offers `Try again`; pressing `Preview` in the main window does the same. So does applying a profile or a format by hand. Nothing restarts it automatically, also not when an unplugged camera returns.

## 9. Tray menu

Do not add an app-name header or decorative spacer.

Concept:

```text
Open
Preview                 # immediate with one usable device; submenu with >1
────────────────
AVerMedia PW513  ›
    Video calls     ●
    Desk
    Wide shot
Other device       ›
    ...
────────────────
☑ Start with system
☑ Apply profile on start
────────────────
Check for updates…      # "Update available: X…" when one is pending
Preferences
Quit
```

Each device has its own profile submenu. Selecting a profile applies it immediately.

`Start with system` and `Apply profile on start` are the same settings shown in Preferences, not duplicate state.

`Check for updates…` runs a manual check (D020): it reveals the main window first and then shows the result dialog, or an error dialog when the check fails. When an automatic check found a newer stable release while the main window was hidden, the item reads `Update available: X…` instead and opens the release dialog; the window is never opened by the automatic check itself. The release dialog offers the in-app update unless the build disables it (package-manager builds).

The tray icon reflects the aggregate device state (D019): amber while any device's effective status is Busy (confirmed), else yellow while any is Possibly-in-use (explicitly uncertain), else blue while any is Previewing, else green while any device's effective status is Available; a device whose resolved status is Disconnected never turns the tray green. With no usable device it is the neutral brand mark. State-colored icons keep explicit fills; the neutral mark re-tints on color-scheme changes.

## 10. Preferences window

Separate small window. MVP settings:

- Start with system
- Apply profile on start
- Notify on meaningful partial/default-profile apply failures
- Check for updates automatically (on by default; D020)
- Log level: debug / info / warn / error (applies at once)
- Log to file (takes effect after a restart)

There is only one Preferences window; opening it again brings it to the front. `Start with system` reflects the autostart entry itself.

Avoid turning Preferences into a second camera-control UI.

## 11. Main-window close / activation

- Closing the main window hides it and leaves the tray application running.
- `Quit` exits.
- Launching V4Lens while an instance already exists activates/shows that instance instead of displaying an "already running" dead end.
