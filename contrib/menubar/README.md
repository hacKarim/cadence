# CadenceBar: cadence in the macOS menu bar

A small native app (AppKit, one Swift file, no Xcode project) that runs `cadence daemon` as its child and shows it in
the menu bar. Quit the app and nothing is scheduled any more.

```sh
contrib/menubar/build.sh          # builds and installs ~/Applications/CadenceBar.app
open ~/Applications/CadenceBar.app
```

- **Icon** (a metronome), by state:
  - outline: scheduling on, nothing to do
  - filled, the arm ticking left/right, with the workflow's name: a workflow is running
  - orange, with a number: runs waiting for your approval
  - red with « ! »: a run failed since you last opened the menu (opening it clears the mark)
  - blue: a run is parked on a usage limit and will resume by itself
  - dimmed: scheduling paused
- **Menu**: pause/start scheduling; runs waiting for you (Approve, Reject, Show details, Show log, Open ready folder);
  running, parked and failed runs; the next time each scheduled workflow fires (from `cadence next`, so the daemon's own
  parser); recent runs; « Open cadence TUI… » (⌘T); the workflows folder and `~/.cadence/daemon.log`; « Open at
  login » (writes `~/Library/LaunchAgents/com.cadence.menubar.plist`).
- **Show details** and clicking a run open the TUI in Terminal on that run (`cadence tui <run-id>`).
- **Notifications**: a banner when a run starts waiting for approval, and when an approve or reject finishes.
- Approve and Reject both ask first. Approve runs `cadence approve` as its own process (it goes on to run the rest
  of the workflow), logged to `~/.cadence/approve.log`; the icon follows the continued run like any other.
- Quitting sends the daemon SIGTERM, waits up to 5 s, then kills it; a step cut short is marked interrupted.
- It refuses to start a second daemon if `cadence daemon` already runs elsewhere (a terminal or `cadence daemon
  install`).
- `CadenceBar --check` prints the schedule and recent runs without opening the menu bar;
  `CadenceBar --render-icons DIR` writes each state's icon as a PNG.
- "Open ready folder" appears once you name a folder for your workflows' results: `CADENCEBAR_READY`, or
  `defaults write com.cadence.menubar ReadyFolder ~/path/to/results` (an app opened from Finder does not see shell
  variables).
