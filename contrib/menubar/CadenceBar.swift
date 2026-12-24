// CadenceBar: a macOS menu bar app that runs `cadence daemon` and shows what it is doing.
//
//   - The icon says whether cadence is idle, running a workflow, or waiting for your approval (with a count).
//   - Runs waiting for approval can be approved, rejected or read from the menu.
//   - The daemon is a child of the app: quit the app and nothing is scheduled any more.
//
// Build: contrib/menubar/build.sh (no Xcode project needed).
import AppKit
import Foundation

// MARK: - Configuration

let home = FileManager.default.homeDirectoryForCurrentUser.path
let cadenceDir = home + "/.cadence"
let workflowsDir = cadenceDir + "/workflows"
let daemonLog = cadenceDir + "/daemon.log"
/// Optional folder behind "Open ready folder", where your workflows leave their results: the CADENCEBAR_READY
/// environment variable, or `defaults write com.cadence.menubar ReadyFolder <path>` (an app opened from Finder
/// does not see your shell's variables). With neither, the item is not shown.
let readyDir: String? = {
    let raw = ProcessInfo.processInfo.environment["CADENCEBAR_READY"]
        ?? UserDefaults.standard.string(forKey: "ReadyFolder")
    guard let raw = raw, !raw.isEmpty else { return nil }
    return (raw as NSString).expandingTildeInPath
}()
/// Launched from Finder or at login, an app gets a bare PATH: cadence, claude, node and adb live in Homebrew.
let toolPath = [home + "/.local/bin", "/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin",
                "/usr/bin", "/bin", "/usr/sbin", "/sbin"].joined(separator: ":")

func cadenceBinary() -> String {
    for p in ["/opt/homebrew/bin/cadence", "/usr/local/bin/cadence", home + "/go/bin/cadence"]
    where FileManager.default.isExecutableFile(atPath: p) { return p }
    return "cadence"
}

func toolEnv() -> [String: String] {
    var env = ProcessInfo.processInfo.environment
    env["PATH"] = toolPath
    return env
}

/// Runs cadence with arguments and returns its combined output (blocking; call off the main thread).
@discardableResult
func cadence(_ args: [String]) -> (status: Int32, output: String) {
    let p = Process()
    p.executableURL = URL(fileURLWithPath: cadenceBinary())
    p.arguments = args
    p.environment = toolEnv()
    let pipe = Pipe()
    p.standardOutput = pipe
    p.standardError = pipe
    do { try p.run() } catch { return (-1, "could not start cadence: \(error)") }
    let data = pipe.fileHandleForReading.readDataToEndOfFile()
    p.waitUntilExit()
    return (p.terminationStatus, String(decoding: data, as: UTF8.self))
}

// MARK: - Model

struct Run {
    let id: Int
    let workflow: String
    let status: String
    let started: String
}

/// Parses `cadence runs`: "13    ig-jeu    blocked    33.8s    2026-12-23 00:36". The duration column is blank
/// while a run is going or waiting, so the start time is read from the last two fields when they look like one.
func parseRuns(_ text: String) -> [Run] {
    text.split(separator: "\n").compactMap { line in
        let f = line.split(separator: " ", omittingEmptySubsequences: true).map(String.init)
        guard f.count >= 3, let id = Int(f[0]) else { return nil }
        var started = ""
        if f.count >= 5,
           f[f.count - 2].range(of: #"^\d{4}-\d{2}-\d{2}$"#, options: .regularExpression) != nil,
           f[f.count - 1].range(of: #"^\d{1,2}:\d{2}(:\d{2})?$"#, options: .regularExpression) != nil {
            started = f[f.count - 2] + " " + f[f.count - 1]
        }
        return Run(id: id, workflow: f[1], status: f[2], started: started)
    }
}

struct Schedule {
    let workflow: String
    let description: String
    let next: Date?
}

/// When each scheduled workflow fires next, from `cadence next`: cadence's own schedule parser, so every syntax the
/// daemon accepts (names, ranges, descriptors, time zones) is read the same way here.
func readSchedules() -> [Schedule] {
    let iso = ISO8601DateFormatter()
    return cadence(["next"]).output.split(separator: "\n").compactMap { line in
        let f = line.split(separator: "\t", omittingEmptySubsequences: false).map(String.init)
        guard f.count >= 2 else { return nil }
        if f[0] == "error" {
            return Schedule(workflow: f[1], description: f.count > 2 ? f[2] : "", next: nil)
        }
        return Schedule(workflow: f[1], description: f.count > 2 ? f[2] : "", next: iso.date(from: f[0]))
    }
}

// MARK: - App

final class App: NSObject, NSApplicationDelegate, NSMenuDelegate {
    let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
    let menu = NSMenu()
    var daemon: Process?
    var quickExits = 0          // daemon exits within a minute of starting, in a row
    var daemonStarted = Date()
    var runs: [Run] = []
    var schedules: [Schedule] = []
    var schedulesAt = Date.distantPast
    var notified = Set<Int>()
    var busy: [Int: String] = [:]          // run id -> "approving" / "rejecting"
    var timer: Timer?
    let defaults = UserDefaults.standard
    let queue = DispatchQueue(label: "cadencebar")

    var schedulingOn: Bool {
        get { defaults.object(forKey: "schedulingOn") as? Bool ?? true }
        set { defaults.set(newValue, forKey: "schedulingOn") }
    }

    func applicationDidFinishLaunching(_ n: Notification) {
        menu.delegate = self
        item.menu = menu
        handleSignals()
        // Runs blocked before the app started are already known: notify only for new ones.
        let first = parseRuns(cadence(["runs"]).output)
        notified = Set(first.filter { $0.status == "blocked" }.map(\.id))
        if defaults.object(forKey: "seenFailures") == nil {         // old failures are not news
            seenFailures = Set(first.filter { $0.status == "failed" }.map(\.id))
        }
        if schedulingOn { startDaemon() }
        refresh()
        timer = Timer.scheduledTimer(withTimeInterval: 5, repeats: true) { [weak self] _ in self?.refresh() }
    }

    func applicationWillTerminate(_ n: Notification) { stopDaemon() }

    /// `kill`, logout and launchd send SIGTERM, which skips applicationWillTerminate: stop the daemon there too,
    /// or it would be left running without the app.
    var signalSources: [DispatchSourceSignal] = []
    func handleSignals() {
        for sig in [SIGTERM, SIGINT, SIGHUP] {
            signal(sig, SIG_IGN)
            let src = DispatchSource.makeSignalSource(signal: sig, queue: .main)
            src.setEventHandler { [weak self] in
                self?.stopDaemon()
                exit(0)
            }
            src.resume()
            signalSources.append(src)
        }
    }

    // MARK: daemon

    func startDaemon() {
        guard daemon == nil || daemon?.isRunning == false else { return }
        if alreadyRunningElsewhere() {
            alert("A cadence daemon is already running", "Another `cadence daemon` (a terminal or launchd) is running. Stop it first so two schedulers do not fire the same workflow.")
            schedulingOn = false
            return
        }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: cadenceBinary())
        p.arguments = ["daemon"]
        p.environment = toolEnv()
        p.currentDirectoryURL = URL(fileURLWithPath: home)
        if !FileManager.default.fileExists(atPath: daemonLog) {
            FileManager.default.createFile(atPath: daemonLog, contents: nil)
        }
        if let log = FileHandle(forWritingAtPath: daemonLog) {
            log.seekToEndOfFile()
            log.write("\n--- started by CadenceBar \(Date()) ---\n".data(using: .utf8)!)
            p.standardOutput = log
            p.standardError = log
        }
        p.terminationHandler = { [weak self] proc in
            DispatchQueue.main.async {
                guard let self else { return }
                // stopDaemon() clears `daemon` first, so a stop the app asked for never lands here. Any other exit
                // (a crash, or a `kill` from outside) is restarted while scheduling is on. A daemon that keeps
                // dying within a minute of starting gets three tries, then scheduling is switched off with an alert.
                if self.daemon === proc && self.schedulingOn {
                    self.daemon = nil
                    let reason = proc.terminationReason == .exit ? "exited with status \(proc.terminationStatus)" : "crashed (signal \(proc.terminationStatus))"
                    if let log = FileHandle(forWritingAtPath: daemonLog) {
                        log.seekToEndOfFile()
                        log.write("--- daemon \(reason) at \(Date()); restarting ---\n".data(using: .utf8)!)
                    }
                    self.quickExits = Date().timeIntervalSince(self.daemonStarted) < 60 ? self.quickExits + 1 : 0
                    if self.quickExits >= 3 {
                        self.schedulingOn = false
                        self.alert("Cadence keeps stopping", "The scheduler \(reason) three times in a row right after starting. Scheduling is off; see ~/.cadence/daemon.log.")
                    } else {
                        DispatchQueue.main.asyncAfter(deadline: .now() + 5) { self.startDaemon() }
                    }
                }
                self.render()
            }
        }
        do { try p.run(); daemon = p; daemonStarted = Date() } catch { alert("Could not start cadence", "\(error)") }
        render()
    }

    /// SIGTERM, then up to `grace` seconds for cadence to stop, then SIGKILL. A step cut short this way is marked
    /// interrupted by cadence and picked up by its next run; the app never hangs on quit or logout.
    func stopDaemon(grace: TimeInterval = 5) {
        guard let p = daemon, p.isRunning else { daemon = nil; return }
        daemon = nil
        p.terminate()
        let deadline = Date().addingTimeInterval(grace)
        while p.isRunning && Date() < deadline { usleep(100_000) }
        if p.isRunning { kill(p.processIdentifier, SIGKILL) }
        render()
    }

    func alreadyRunningElsewhere() -> Bool {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/pgrep")
        p.arguments = ["-f", "^([^ ]*/)?cadence daemon( |$)"]   // the cadence binary itself, not a shell mentioning it
        let pipe = Pipe(); p.standardOutput = pipe
        try? p.run(); p.waitUntilExit()
        let pids = String(decoding: pipe.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
            .split(separator: "\n").compactMap { Int32($0) }
        return pids.contains { $0 != daemon?.processIdentifier }
    }

    var daemonRunning: Bool { daemon?.isRunning == true }

    // MARK: state

    func refresh() {
        queue.async {
            let r = parseRuns(cadence(["runs"]).output)
            let fresh = Date().timeIntervalSince(self.schedulesAt) < 30
            let s = fresh ? nil : readSchedules()
            DispatchQueue.main.async {
                self.runs = r
                if let s { self.schedules = s; self.schedulesAt = Date() }
                let seen = self.seenFailures
                for run in r where run.status == "failed" && !seen.contains(run.id) && !self.notified.contains(run.id) {
                    self.notified.insert(run.id)
                    self.notify("\(run.workflow) failed", "Run \(run.id) failed. Open the cadence menu for details.")
                }
                for run in r where run.status == "blocked" && !self.notified.contains(run.id) {
                    self.notified.insert(run.id)
                    self.notify("\(run.workflow) is waiting for you", "Run \(run.id) needs your approval. Open the cadence menu.")
                }
                self.render()
            }
        }
    }

    var blocked: [Run] { runs.filter { $0.status == "blocked" } }
    var running: [Run] { runs.filter { $0.status == "running" || $0.status == "pending" || $0.status == "ready" } }
    /// Parked on a usage limit: will resume by itself.
    var limited: [Run] { runs.filter { $0.status == "waiting" } }
    /// Failed runs the user has not seen yet (opening the menu marks them seen). A rejected run is "cancelled",
    /// which is the user's own answer, not a failure. Seen is kept per run id: runs do not fail in id order.
    var seenFailures: Set<Int> {
        get { Set((defaults.array(forKey: "seenFailures") as? [Int]) ?? []) }
        // A plain [Int]: UserDefaults throws on an ArraySlice, and AppKit would swallow that exception.
        set { defaults.set(Array(Array(newValue).sorted().suffix(500)), forKey: "seenFailures") }
    }
    var unseenFailures: [Run] {
        let seen = seenFailures
        return runs.filter { $0.status == "failed" && !seen.contains($0.id) }
    }

    var swing = 0                 // animation frame while something runs
    var animTimer: Timer?

    /// The metronome, tinted for the state. `mirrored` flips it left-right: the body is symmetric, so only the arm
    /// moves, and alternating the two while a workflow runs makes the pendulum tick.
    func icon(filled: Bool, mirrored: Bool, tint: NSColor?) -> NSImage? {
        var cfg = NSImage.SymbolConfiguration(pointSize: 14, weight: .medium)
        if let tint { cfg = cfg.applying(NSImage.SymbolConfiguration(paletteColors: [tint])) }
        guard let base = NSImage(systemSymbolName: filled ? "metronome.fill" : "metronome", accessibilityDescription: "cadence")?
            .withSymbolConfiguration(cfg) else { return nil }
        let size = base.size
        let img = NSImage(size: size, flipped: false) { rect in
            if mirrored {
                let ctx = NSGraphicsContext.current!.cgContext
                ctx.translateBy(x: rect.width, y: 0)
                ctx.scaleBy(x: -1, y: 1)
            }
            base.draw(in: rect)
            return true
        }
        img.isTemplate = (tint == nil)
        return img
    }

    func render() {
        guard let button = item.button else { return }
        let isRunning = !running.isEmpty || !busy.isEmpty
        let tint: NSColor?
        var title = ""
        var tip: String
        if !blocked.isEmpty {
            tint = .systemOrange; title = " \(blocked.count)"
            tip = "cadence: \(blocked.count) waiting for your approval"
        } else if !unseenFailures.isEmpty {
            tint = .systemRed; title = " !"
            tip = "cadence: \(unseenFailures.map { "\($0.workflow) #\($0.id)" }.joined(separator: ", ")) failed"
        } else if !limited.isEmpty {
            tint = .systemBlue
            tip = "cadence: parked on a usage limit, resumes by itself"
        } else {
            tint = nil
            tip = daemonRunning ? "cadence: scheduling on" : "cadence: scheduling off"
        }
        if isRunning {
            let names = running.map(\.workflow) + busy.keys.compactMap { id in runs.first { $0.id == id }?.workflow }
            if blocked.isEmpty && unseenFailures.isEmpty { title = " " + (names.first ?? "") }
            tip = "cadence: running " + names.joined(separator: ", ")
            if animTimer == nil {
                animTimer = Timer.scheduledTimer(withTimeInterval: 0.45, repeats: true) { [weak self] _ in
                    guard let self else { return }
                    self.swing += 1
                    self.render()
                }
            }
        } else {
            animTimer?.invalidate(); animTimer = nil; swing = 0
        }
        button.image = icon(filled: isRunning || !blocked.isEmpty, mirrored: isRunning && swing % 2 == 1, tint: tint)
        button.appearsDisabled = !daemonRunning && blocked.isEmpty && !isRunning
        button.title = title
        button.imagePosition = .imageLeading
        button.toolTip = tip
    }

    func menuWillOpen(_ menu: NSMenu) {
        // Opening the menu counts as seeing the failures: the red mark clears.
        let unseen = unseenFailures.map(\.id)
        if !unseen.isEmpty {
            seenFailures = seenFailures.union(unseen)
            DispatchQueue.main.async { self.render() }
        }
    }

    // MARK: menu

    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        let df = DateFormatter(); df.dateFormat = "EEE d MMM HH:mm"

        header(menu, daemonRunning ? "Scheduling on" : "Scheduling off")
        let toggle = NSMenuItem(title: daemonRunning ? "Pause scheduling" : "Start scheduling",
                                action: #selector(toggleDaemon), keyEquivalent: "")
        toggle.target = self
        menu.addItem(toggle)
        menu.addItem(.separator())

        header(menu, blocked.isEmpty ? "Nothing waiting for you" : "Waiting for you (\(blocked.count))")
        for run in blocked {
            let m = NSMenuItem(title: "\(run.workflow)  #\(run.id)  ·  \(run.started)", action: nil, keyEquivalent: "")
            let sub = NSMenu()
            if let state = busy[run.id] {
                sub.addItem(disabled(state + "…"))
            } else {
                sub.addItem(action("Approve", #selector(approve(_:)), run.id))
                sub.addItem(action("Reject", #selector(reject(_:)), run.id))
            }
            sub.addItem(.separator())
            sub.addItem(action("Show details (TUI)", #selector(details(_:)), run.id))
            sub.addItem(action("Show log", #selector(showLog(_:)), run.id))
            if readyDir != nil { sub.addItem(action("Open ready folder", #selector(openReady), run.id)) }
            m.submenu = sub
            menu.addItem(m)
        }
        for run in running {
            let mi = NSMenuItem(title: "Running: \(run.workflow) #\(run.id)  ·  since \(run.started)", action: #selector(details(_:)), keyEquivalent: "")
            mi.target = self; mi.tag = run.id
            menu.addItem(mi)
        }
        for run in limited { menu.addItem(disabled("Parked on a usage limit: \(run.workflow) #\(run.id)")) }
        for run in unseenFailures {
            let mi = NSMenuItem(title: "Failed: \(run.workflow) #\(run.id)  ·  \(run.started)", action: #selector(details(_:)), keyEquivalent: "")
            mi.target = self; mi.tag = run.id
            menu.addItem(mi)
        }
        menu.addItem(.separator())

        header(menu, "Next")
        for s in schedules.prefix(8) {
            let when = s.next.map { df.string(from: $0) } ?? "?"
            let mi = disabled("\(when)   \(s.workflow)")
            mi.toolTip = s.description
            menu.addItem(mi)
        }
        if schedules.isEmpty { menu.addItem(disabled("No scheduled workflows")) }
        menu.addItem(.separator())

        header(menu, "Recent")
        for run in runs.filter({ $0.status != "blocked" }).prefix(5) {
            let mark = ["succeeded": "✓", "failed": "✗", "running": "…", "skipped": "–"][run.status] ?? "·"
            let mi = NSMenuItem(title: "\(mark) \(run.workflow) #\(run.id)  ·  \(run.started)",
                                action: #selector(details(_:)), keyEquivalent: "")
            mi.target = self; mi.tag = run.id
            menu.addItem(mi)
        }
        menu.addItem(.separator())

        let tui = action("Open cadence TUI…", #selector(openTUI(_:)), 0)
        tui.keyEquivalent = "t"
        menu.addItem(tui)
        if readyDir != nil { menu.addItem(action("Open ready folder", #selector(openReady), 0)) }
        menu.addItem(action("Open workflows folder", #selector(openWorkflows), 0))
        menu.addItem(action("Open daemon log", #selector(openLog), 0))
        menu.addItem(.separator())
        let login = NSMenuItem(title: "Open at login", action: #selector(toggleLogin), keyEquivalent: "")
        login.target = self
        login.state = FileManager.default.fileExists(atPath: loginAgentPath) ? .on : .off
        menu.addItem(login)
        let quit = NSMenuItem(title: "Quit (stops scheduling)", action: #selector(quit), keyEquivalent: "q")
        quit.target = self
        menu.addItem(quit)
    }

    func header(_ menu: NSMenu, _ text: String) {
        let mi = NSMenuItem(title: text, action: nil, keyEquivalent: "")
        mi.attributedTitle = NSAttributedString(string: text, attributes: [
            .font: NSFont.systemFont(ofSize: NSFont.smallSystemFontSize, weight: .semibold),
            .foregroundColor: NSColor.secondaryLabelColor])
        mi.isEnabled = false
        menu.addItem(mi)
    }
    func disabled(_ t: String) -> NSMenuItem { let m = NSMenuItem(title: t, action: nil, keyEquivalent: ""); m.isEnabled = false; return m }
    func action(_ t: String, _ sel: Selector, _ tag: Int) -> NSMenuItem {
        let m = NSMenuItem(title: t, action: sel, keyEquivalent: ""); m.target = self; m.tag = tag; return m
    }

    // MARK: actions

    @objc func toggleDaemon() {
        if daemonRunning { schedulingOn = false; stopDaemon() } else { schedulingOn = true; startDaemon() }
    }

    @objc func approve(_ sender: NSMenuItem) {
        let id = sender.tag
        guard let run = runs.first(where: { $0.id == id }) else { return }
        let a = NSAlert()
        a.messageText = "Approve \(run.workflow) #\(id)?"
        a.informativeText = "The step that was waiting runs now. Read “Show details” first if you have not."
        a.addButton(withTitle: "Approve"); a.addButton(withTitle: "Cancel")
        NSApp.activate(ignoringOtherApps: true)
        guard a.runModal() == .alertFirstButtonReturn else { return }
        answer(id, "approve", "approving", run.workflow)
    }

    @objc func reject(_ sender: NSMenuItem) {
        let id = sender.tag
        guard let run = runs.first(where: { $0.id == id }) else { return }
        let a = NSAlert()
        a.messageText = "Reject \(run.workflow) #\(id)?"
        a.informativeText = "The run ends here and nothing continues from it. This cannot be undone."
        a.alertStyle = .warning
        a.addButton(withTitle: "Reject"); a.addButton(withTitle: "Cancel")
        NSApp.activate(ignoringOtherApps: true)
        guard a.runModal() == .alertFirstButtonReturn else { return }
        answer(id, "reject", "rejecting", run.workflow)
    }

    /// Runs `cadence approve|reject` as its own process. `approve` records the yes and then runs the rest of the
    /// workflow in that same process, which can take a long time: nothing waits on it, and the icon keeps showing
    /// the continued run like any other. Its output goes to ~/.cadence/approve.log.
    func answer(_ id: Int, _ verb: String, _ state: String, _ workflow: String) {
        busy[id] = state
        render()
        let p = Process()
        p.executableURL = URL(fileURLWithPath: cadenceBinary())
        p.arguments = [verb, String(id)]
        p.environment = toolEnv()
        p.currentDirectoryURL = URL(fileURLWithPath: home)
        let out = Pipe()
        p.standardOutput = out
        p.standardError = out
        var collected = Data()
        let lock = NSLock()
        out.fileHandleForReading.readabilityHandler = { h in
            let d = h.availableData
            lock.lock(); collected.append(d); lock.unlock()
        }
        p.terminationHandler = { [weak self] proc in
            out.fileHandleForReading.readabilityHandler = nil
            lock.lock(); collected.append(out.fileHandleForReading.readDataToEndOfFile()); let text = String(decoding: collected, as: UTF8.self); lock.unlock()
            if let log = FileHandle(forWritingAtPath: cadenceDir + "/approve.log") ?? {
                FileManager.default.createFile(atPath: cadenceDir + "/approve.log", contents: nil)
                return FileHandle(forWritingAtPath: cadenceDir + "/approve.log") }() {
                log.seekToEndOfFile()
                log.write("--- CadenceBar: cadence \(verb) \(id), \(Date()) ---\n\(text)\n".data(using: .utf8)!)
                try? log.close()
            }
            DispatchQueue.main.async {
                guard let self else { return }
                self.busy[id] = nil
                let recorded = verb == "approve"
                    ? text.contains("approved ")              // "approved <steps> of run N; continuing"
                    : proc.terminationStatus == 0
                if !recorded {
                    self.notify("\(workflow) #\(id): \(verb) failed", self.oneLine(String(text.suffix(160))))
                    self.showText("cadence \(verb) \(id)", text)
                } else if verb == "approve" {
                    let ended = text.range(of: #"run \d+ (succeeded|failed|blocked|cancelled)"#, options: .regularExpression)
                        .map { String(text[$0]) } ?? "ended"
                    self.notify("\(workflow) #\(id) approved", "The continued \(ended).")
                } else {
                    self.notify("\(workflow) #\(id) rejected", "Nothing continues from it.")
                }
                self.refresh()
            }
        }
        do { try p.run() } catch {
            busy[id] = nil
            alert("Could not start cadence \(verb)", "\(error)")
        }
    }

    func oneLine(_ s: String) -> String { s.split(whereSeparator: \.isNewline).joined(separator: " ") }

    @objc func details(_ sender: NSMenuItem) { launchTUI(run: sender.tag) }

    @objc func showLog(_ sender: NSMenuItem) {
        let id = sender.tag
        queue.async {
            let r = cadence(["logs", String(id)])
            DispatchQueue.main.async { self.showText("cadence run #\(id)", r.output) }
        }
    }

    /// The full-screen TUI in a new Terminal window; from a run's menu it opens on that run (`cadence tui <id>`).
    @objc func openTUI(_ sender: NSMenuItem) { launchTUI(run: sender.tag) }

    func launchTUI(run id: Int) {
        let args = id > 0 ? " tui \(id)" : ""
        let cmd = "export PATH=\\\"\(toolPath):$PATH\\\"; clear; exec \(cadenceBinary())\(args)"
        let script = "tell application \"Terminal\"\n activate\n do script \"\(cmd)\"\nend tell"
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        p.arguments = ["-e", script]
        try? p.run()
    }

    @objc func openReady() { if let d = readyDir { open(d) } }
    @objc func openWorkflows() { open(workflowsDir) }
    @objc func openLog() { open(daemonLog) }
    func open(_ path: String) { NSWorkspace.shared.open(URL(fileURLWithPath: path)) }

    @objc func quit() { NSApp.terminate(nil) }

    // MARK: login item (a LaunchAgent that opens the app once at login; it does not keep it alive)

    var loginAgentPath: String { home + "/Library/LaunchAgents/com.cadence.menubar.plist" }

    @objc func toggleLogin() {
        let fm = FileManager.default
        if fm.fileExists(atPath: loginAgentPath) {
            try? fm.removeItem(atPath: loginAgentPath)
            return
        }
        let plist: [String: Any] = [
            "Label": "com.cadence.menubar",
            "ProgramArguments": ["/usr/bin/open", "-a", Bundle.main.bundlePath],
            "RunAtLoad": true,
        ]
        if let data = try? PropertyListSerialization.data(fromPropertyList: plist, format: .xml, options: 0) {
            try? fm.createDirectory(atPath: home + "/Library/LaunchAgents", withIntermediateDirectories: true)
            fm.createFile(atPath: loginAgentPath, contents: data)
        }
    }

    // MARK: UI helpers

    var textWindows: [NSWindow] = []

    func showText(_ title: String, _ text: String) {
        let w = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 760, height: 520),
                         styleMask: [.titled, .closable, .resizable], backing: .buffered, defer: false)
        w.title = title
        w.isReleasedWhenClosed = false
        let scroll = NSTextView.scrollableTextView()
        let tv = scroll.documentView as! NSTextView
        tv.isEditable = false
        tv.font = .monospacedSystemFont(ofSize: 12, weight: .regular)
        tv.string = text
        tv.textContainerInset = NSSize(width: 10, height: 10)
        w.contentView = scroll
        w.center()
        textWindows.append(w)
        NSApp.activate(ignoringOtherApps: true)
        w.makeKeyAndOrderFront(nil)
    }

    func alert(_ title: String, _ text: String) {
        let a = NSAlert(); a.messageText = title; a.informativeText = text
        NSApp.activate(ignoringOtherApps: true)
        a.runModal()
    }

    /// A banner through osascript: works for an unsigned app without asking for notification rights.
    func notify(_ title: String, _ body: String) {
        func q(_ s: String) -> String { s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"") }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        p.arguments = ["-e", "display notification \"\(q(body))\" with title \"cadence\" subtitle \"\(q(title))\" sound name \"Glass\""]
        try? p.run()
    }
}

// `CadenceBar --check`: print what the menu would show, without the menu bar.
if CommandLine.arguments.contains("--check") {
    let df = DateFormatter(); df.dateFormat = "EEE d MMM HH:mm zzz"
    for s in readSchedules() { print("next  \(s.next.map { df.string(from: $0) } ?? "?")  \(s.workflow)") }
    for r in parseRuns(cadence(["runs"]).output).prefix(5) { print("run   #\(r.id) \(r.workflow) \(r.status) \(r.started)") }
    exit(0)
}

// `CadenceBar --render-icons DIR`: write every state's icon as a PNG, to look at them without the menu bar.
if let i = CommandLine.arguments.firstIndex(of: "--render-icons"), i + 1 < CommandLine.arguments.count {
    let dir = CommandLine.arguments[i + 1]
    let a = App()
    let states: [(String, Bool, Bool, NSColor?)] = [
        ("idle", false, false, nil), ("running-tick", true, false, nil), ("running-tock", true, true, nil),
        ("waiting", true, false, .systemOrange), ("failed", false, false, .systemRed), ("limit", false, false, .systemBlue)]
    for (name, filled, mirrored, tint) in states {
        guard let img = a.icon(filled: filled, mirrored: mirrored, tint: tint) else { continue }
        let big = NSImage(size: NSSize(width: 80, height: 80), flipped: false) { r in
            (tint == nil ? NSColor.white : NSColor.windowBackgroundColor).setFill(); r.fill()
            img.draw(in: r.insetBy(dx: 16, dy: 16)); return true
        }
        if let tiff = big.tiffRepresentation, let rep = NSBitmapImageRep(data: tiff),
           let png = rep.representation(using: .png, properties: [:]) {
            try? png.write(to: URL(fileURLWithPath: dir + "/" + name + ".png"))
        }
    }
    exit(0)
}

let app = NSApplication.shared
let delegate = App()
app.delegate = delegate
app.setActivationPolicy(.accessory)   // menu bar only, no Dock icon
app.run()
