# RemView client

Windows app for viewing and controlling a machine on the RemView node network: pick a host from the list, press **Join**.

- **First run:** enter the hub address, the hub certificate fingerprint and a pairing code (`remview-hub node code`). Enrollment runs `remview node enroll`, which writes the node file (`%APPDATA%\RemView\node.json`, or `$REMVIEW_NODE`).
- **Host list:** fetched from the hub over TLS pinned to the fingerprint, refreshed every 5 s, online hosts first. Double-click or Join starts a session.
- **Session:** the app launches `remview node connect --peer-device ID --native-player remview-player.exe` with the chosen transport (automatic, direct, relay), screen size and optional `--km`. If an attempt fails with "pairing did not complete" the app retries twice (the hub-side cause, a dead host staying registered, is fixed; the retry covers a host that is mid-restart).
- **Keyboard and mouse:** with the option on, click the control window or press the chord to grab input; Ctrl+Alt+Shift+F12 releases it. The host must have enrolled this PC as a controller and run with `--km`.
- **Remote screen size** must equal the host monitor's resolution.

Build: `powershell client\build.ps1` (needs the .NET 8 SDK, Go, and `out\native-video\Release\remview-player.exe`). Output goes to `client\dist`, which holds `RemViewClient.exe`, `remview.exe` and `remview-player.exe`; keep them together.

Not done: auto-detecting the host's resolution, an in-window video surface (video opens in the native player's own window), and an installer.
