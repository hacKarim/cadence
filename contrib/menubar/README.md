# CadenceBar: cadence in the macOS menu bar

A small native app (AppKit, one Swift file, no Xcode project) that runs `cadence daemon` as its child and shows it in
the menu bar. Quit the app and nothing is scheduled any more.

```sh
contrib/menubar/build.sh          # builds and installs ~/Applications/CadenceBar.app
open ~/Applications/CadenceBar.app
```

- **Icon**: clock = scheduling on, nothing waiting · circling arrows = a workflow is running · bell with a number =
  runs waiting for your approval · pause = scheduling off.
- **Menu**: pause/start scheduling; runs waiting for you (Approve, Reject, Show details, Open ready folder); the next
  time each scheduled workflow fires (computed from its `schedule` and `timezone`); recent runs; open the workflows
  folder or `~/.cadence/daemon.log`; "Open at login" (writes `~/Library/LaunchAgents/com.cadence.menubar.plist`).
- **Notifications**: a banner when a run starts waiting for approval, and when an approve or reject finishes.
- It refuses to start a second daemon if `cadence daemon` already runs elsewhere (a terminal or `cadence daemon
  install`).
- `CadenceBar --check` prints the schedule and recent runs without opening the menu bar.
- `CADENCEBAR_READY` sets the folder behind "Open ready folder".
