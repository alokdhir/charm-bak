import CharmBakCore
import ServiceManagement
import SwiftUI

/// The menu bar app: a thin shell. It starts charm-bak-daemon (bundled
/// inside it), which owns the schedule and every restic call, and shows
/// the daemon's state. The menu is just another socket client.
@main
struct CharmBakApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate
    @State private var model = AppModel()

    init() {
        // `--render-icon <dir>` writes the app icon's .iconset; build.sh
        // runs it so the icon comes from the same geometry as the menu bar.
        if let i = CommandLine.arguments.firstIndex(of: "--render-icon"), i + 1 < CommandLine.arguments.count {
            do {
                try StrataIcon.renderIconset(to: URL(filePath: CommandLine.arguments[i + 1]))
                exit(0)
            } catch {
                FileHandle.standardError.write(Data("render-icon: \(error)\n".utf8))
                exit(1)
            }
        }
        // `charm-bak.app/Contents/MacOS/charm-bak --update-test` downloads
        // the latest release and checks it as Update would, prints the
        // outcome and exits; it never installs.
        if CommandLine.arguments.contains("--update-test") {
            exit(Updater.selfTest())
        }
        // `open -a charm-bak --args --probe` runs the Full Disk Access probe
        // at launch, so it can be scripted; results go to probe.log.
        if CommandLine.arguments.contains("--probe") {
            AccessProbe.run()
            if CommandLine.arguments.contains("--quit") {
                exit(0)
            }
        }
    }

    var body: some Scene {
        MenuBarExtra {
            AppMenu(model: model)
        } label: {
            Image(nsImage: StrataIcon.menuBar(model.icon))
        }
    }
}

/// Stops the daemon whenever the app terminates in an orderly way (the
/// menu's Quit, `quit app` from AppleScript, logout). A crash or kill is
/// covered by the daemon's own -exit-with-parent.
final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationWillTerminate(_ notification: Notification) {
        DaemonSupervisor.shared.stop()
        // An update downloaded and left for later goes in now.
        MainActor.assumeIsolated { Updater.shared.installOnQuit() }
    }
}

/// What the menu shows, read from the daemon: after every event that can
/// change it, and once a minute (overdue changes with time alone).
@Observable
@MainActor
final class AppModel {
    struct Summary: Sendable {
        var reachable = false
        /// Set when the daemon speaks another protocol version.
        var mismatch: String?
        var state: AppState = .idle
        var paused = false
        var configured = false
        var sources = 0
        var failing = 0
        var skipped = 0
        var overdue = 0
        /// Paired hosts, this Mac included, and how many are answering.
        var hosts = 0
        var online = 0
        /// Each host and when it last made a snapshot, in the daemon's order.
        var hostRuns: [HostRun] = []
        /// What's running on this Mac and what restarting would do to it,
        /// for the update prompt; nil when nothing is.
        var busy: String?
    }

    struct HostRun: Sendable {
        var name: String
        var lastBackup: Date?
    }

    var summary = Summary()
    var daemonProblem: String?
    var unreachableSince: Date? = Date()
    var diskAccess = AccessProbe.hasFullDiskAccess()
    @ObservationIgnored private var ticker: Timer?
    @ObservationIgnored private var refreshing = false
    @ObservationIgnored private var refreshAgain = false

    /// How long "Starting…" is believable before the menu calls it a failure.
    private static let startGrace: TimeInterval = 20

    var paused: Bool { summary.paused }

    /// The daemon isn't usable and that's not just startup.
    var daemonDown: Bool {
        guard !summary.reachable else { return false }
        if summary.mismatch != nil || daemonProblem != nil { return true }
        return unreachableSince.map { Date().timeIntervalSince($0) > Self.startGrace } ?? false
    }

    var icon: StrataIcon.State {
        if summary.failing > 0 || !diskAccess || daemonDown { return .failed }
        return summary.paused ? .paused : .idle
    }

    init() {
        // The build runs this binary with --render-icon; that's not the app.
        if CommandLine.arguments.contains("--render-icon") { return }
        Notifier.shared.start()
        Updater.shared.start()
        Task.detached {
            DaemonSupervisor.shared.ensureRunning()
            await self.requestRefresh()
            self.listen()
        }
        ticker = Timer.scheduledTimer(withTimeInterval: 60, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated {
                self?.diskAccess = AccessProbe.hasFullDiskAccess()
                self?.requestRefresh()
            }
            // Also the safety net for a daemon that went away quietly.
            DispatchQueue.global().async { DaemonSupervisor.shared.ensureRunning() }
        }
    }

    /// Refreshes the summary. Only one refresh runs at a time and requests
    /// made meanwhile collapse into one more, so results always apply in
    /// order and a burst of events costs two reads, not one per event.
    func requestRefresh() {
        if refreshing {
            refreshAgain = true
            return
        }
        refreshing = true
        Task {
            repeat {
                refreshAgain = false
                let s = await Task.detached { Self.fetch() }.value
                summary = s
                Updater.shared.busy = s.busy
                Updater.shared.jobsChanged()
                daemonProblem = DaemonSupervisor.shared.problem
                if s.reachable {
                    unreachableSince = nil
                } else if unreachableSince == nil {
                    unreachableSince = Date()
                }
            } while refreshAgain
            refreshing = false
        }
    }

    /// Reads status and sources from the daemon (blocking; off the main thread).
    nonisolated static func fetch() -> Summary {
        var s = Summary()
        let status: StatusResult
        do {
            status = try DaemonClient.call("status", as: StatusResult.self)
        } catch DaemonClient.Failure.protocolError(let code, let message) where code == "unsupported_protocol" {
            s.mismatch = message
            return s
        } catch {
            return s
        }
        s.reachable = true
        s.state = status.state
        s.paused = status.paused
        s.configured = status.repository != nil
        let sources = try? DaemonClient.call("sources", as: SourcesResult.self).sources
        if let job = status.job ?? status.background?.first {
            s.busy = describe(job, name: sources?.first { $0.id == job.source }?.name)
        }
        if let sources {
            s.sources = sources.count
            s.failing = sources.filter { $0.health == "failed" }.count
            s.skipped = sources.filter { $0.health == "skipped" }.count
            s.overdue = sources.filter { $0.health == "overdue" }.count
        }
        if let hosts = try? DaemonClient.call("hosts", as: HostsResult.self).hosts {
            s.hosts = hosts.count
            s.online = hosts.filter { $0.local || $0.state == "ok" }.count
            // Remotes are relayed (or answered from the daemon's cache when
            // offline), so ask them all at once rather than one by one.
            let last = HostDates(count: hosts.count)
            DispatchQueue.concurrentPerform(iterations: hosts.count) { i in
                let h = hosts[i]
                let list = h.local ? sources : try? DaemonClient.call("sources", host: h.name, as: SourcesResult.self).sources
                let newest = list?.compactMap { $0.lastRun }
                    .filter { $0.kind == "backup" && !$0.snapshot.isEmpty }
                    .map(\.ended).max()
                last.set(i, newest)
            }
            s.hostRuns = hosts.indices.map { HostRun(name: hosts[$0].name, lastBackup: last.get($0)) }
        }
        return s
    }

    /// A running job, and what restarting for an update would do to it.
    nonisolated static func describe(_ job: Job, name: String?) -> String {
        switch job.kind {
        case "backup":
            return "A backup of \(name ?? "a source") is running. Restarting now stops it; it runs again as soon as charm-bak is back."
        case "restore":
            return "A restore is running. Restarting now stops it, and it doesn't resume."
        case "prune":
            return "The repository's cleanup is running. Restarting now stops it; it's tried again within the hour."
        case "check":
            return "The repository check is running. Restarting now stops it; it's tried again later."
        case "rewrite":
            return "Removing files from past snapshots is running. Restarting now stops it, and it doesn't resume."
        case "count":
            return "Counting the snapshots that have something you excluded. Restarting now stops it; exclude it again to start over."
        default:
            return "A \(job.kind) job is running. Restarting now stops it."
        }
    }

    /// Follows the daemon's events; when the connection drops, makes sure
    /// a daemon is running and reconnects.
    nonisolated func listen() {
        while true {
            try? DaemonClient.subscribe { [weak self] event, host in
                // The menu doesn't show progress, and there's one of those
                // a second for the length of a backup.
                if case .progress = event { return }
                if case .jobFinished(let run) = event { Notifier.shared.runFinished(run, host: host) }
                Task { @MainActor in self?.requestRefresh() }
            }
            Task { @MainActor in self.requestRefresh() }
            DaemonSupervisor.shared.ensureRunning()
            sleep(2)
        }
    }

    /// The menu's first line: a colored dot and what it means.
    enum Light {
        case ok, busy, attention, failing, off

        var color: NSColor {
            switch self {
            case .ok: NSColor(srgbRed: 0.0, green: 0.82, blue: 0.53, alpha: 1)      // Charmtone Julep
            case .busy: NSColor(srgbRed: 0.42, green: 0.314, blue: 1, alpha: 1)    // Charmtone Charple
            case .attention: NSColor(srgbRed: 0.96, green: 0.76, blue: 0.2, alpha: 1) // Charmtone Mustard
            case .failing: NSColor(srgbRed: 1, green: 0.341, blue: 0.49, alpha: 1) // Charmtone Coral
            case .off: NSColor.systemGray
            }
        }
    }

    var status: (light: Light, line: String) {
        func n(_ count: Int, _ noun: String) -> String { "\(count) \(noun)\(count == 1 ? "" : "s")" }
        if !summary.reachable {
            if let mismatch = summary.mismatch { return (.failing, mismatch) }
            if let daemonProblem { return (.failing, "Not running: \(daemonProblem)") }
            return daemonDown ? (.failing, "The daemon isn't responding") : (.off, "Starting…")
        }
        // No Full Disk Access means backups silently skip protected folders
        // (Documents, Desktop, Mail): a failure, and it outranks everything.
        if !diskAccess { return (.failing, "No Full Disk Access") }
        if !summary.configured { return (.off, "No repository set up yet") }
        switch summary.state {
        case .running: return (.busy, "Backing up…")
        case .pruning: return (.busy, "Cleaning up the repository…")
        case .paused: return (.off, "Backups paused")
        case .idle: break
        }
        if summary.sources == 0 { return (.off, "No sources yet") }
        // The line counts hosts, never sources (notifications say which
        // source failed); the dot still turns for this Mac's failures.
        let total = max(summary.hosts, 1), online = max(summary.online, 1)
        let line = online == total ? "\(n(total, "host")) online" : "\(online) of \(total) hosts online"
        if summary.failing > 0 { return (.failing, line) }
        if summary.skipped > 0 || summary.overdue > 0 || online < total { return (.attention, line) }
        return (.ok, line)
    }

    func togglePause() {
        let method = summary.paused ? "resume" : "pause"
        Task.detached {
            _ = try? DaemonClient.call(method, as: Empty.self)
            await self.requestRefresh()
        }
    }

    /// The daemon is stopped in AppDelegate.applicationWillTerminate.
    func quit() { NSApplication.shared.terminate(nil) }
}

struct AppMenu: View {
    let model: AppModel
    @State private var openAtLogin = SMAppService.mainApp.status == .enabled

    var body: some View {
        Label {
            Text(model.status.line)
        } icon: {
            Image(nsImage: StrataIcon.dot(model.status.light.color))
        }
        if !model.diskAccess {
            Button("Full Disk Access needed…") { AccessProbe.openSettings() }
        }
        Divider()
        if !model.summary.hostRuns.isEmpty {
            ForEach(model.summary.hostRuns, id: \.name) { h in
                // Information only: an empty action keeps the name in the
                // normal font, where a disabled item would be greyed out.
                Button {} label: {
                    Text(h.name)
                    Text(Self.lastBackup(h.lastBackup))
                }
            }
            Divider()
        }
        Button("Open TUI") { TUILauncher.openInBackground() }
            .keyboardShortcut("o")
            .disabled(TUILauncher.binary == nil)
        Button(model.paused ? "Resume backups" : "Pause backups") { model.togglePause() }
            .disabled(!model.summary.reachable)
        Toggle("Open at login", isOn: $openAtLogin)
            .onChange(of: openAtLogin) { _, on in
                do {
                    if on {
                        try SMAppService.mainApp.register()
                    } else {
                        try SMAppService.mainApp.unregister()
                    }
                } catch {
                    openAtLogin = SMAppService.mainApp.status == .enabled
                }
            }
        Divider()
        UpdateMenu(updater: Updater.shared)
        Button("About charm-bak") { AppInfo.showAbout() }
        Divider()
        Button("Quit charm-bak") { model.quit() }
            .keyboardShortcut("q")
    }
}

/// Results gathered from concurrentPerform, one slot per host.
final class HostDates: @unchecked Sendable {
    private var dates: [Date?]
    private let lock = NSLock()
    init(count: Int) { dates = Array(repeating: nil, count: count) }
    func set(_ i: Int, _ d: Date?) { lock.withLock { dates[i] = d } }
    func get(_ i: Int) -> Date? { lock.withLock { dates[i] } }
}

extension AppMenu {
    static func lastBackup(_ date: Date?) -> String {
        guard let date else { return "No backups yet" }
        if Date().timeIntervalSince(date) < 60 { return "Backed up just now" }
        let f = RelativeDateTimeFormatter()
        f.unitsStyle = .full
        return "Backed up \(f.localizedString(for: date, relativeTo: Date()))"
    }
}

/// The update's line in the menu, when there's one.
struct UpdateMenu: View {
    let updater: Updater

    var body: some View {
        switch updater.phase {
        case .idle:
            Button(updater.checking ? "Checking for updates…" : "Check for Updates…") { updater.checkNow() }
                .disabled(updater.checking)
        case .available(let v):
            Button("Update to \(v)…") { updater.update() }
        case .downloading(let v):
            Text("Downloading \(v)…")
        case .ready(let v):
            if updater.restartWhenIdle {
                Text("\(v) installs when the running job finishes")
                Button("Restart now to update") { updater.restart() }
            } else {
                Button("Restart to update to \(v)…") { updater.update() }
            }
        case .failed(let v, let reason):
            Text("Update to \(v) failed: \(reason)")
            Button("Try again") { updater.update() }
        }
    }
}

enum AppInfo {
    static var version: String {
        let info = Bundle.main.infoDictionary
        let short = info?["CFBundleShortVersionString"] as? String ?? "dev"
        let build = info?["CFBundleVersion"] as? String ?? "?"
        return "\(short) (\(build))"
    }

    static var supportDir: URL { ProtocolInfo.supportDir }

    static let github = URL(string: "https://github.com/alokdhir/charm-bak")!

    /// The standard About panel: the strata icon, name, version and build,
    /// the copyright from Info.plist, and the project's GitHub page.
    @MainActor
    static func showAbout() {
        let credits = NSMutableAttributedString(
            string: "Backups to storage you own, with restic.\n",
            attributes: [.font: NSFont.systemFont(ofSize: NSFont.smallSystemFontSize),
                         .foregroundColor: NSColor.secondaryLabelColor])
        credits.append(NSAttributedString(
            string: "github.com/alokdhir/charm-bak",
            attributes: [.font: NSFont.systemFont(ofSize: NSFont.smallSystemFontSize), .link: github]))
        let centered = NSMutableParagraphStyle()
        centered.alignment = .center
        credits.addAttribute(.paragraphStyle, value: centered, range: NSRange(location: 0, length: credits.length))
        NSApp.activate()
        NSApp.orderFrontStandardAboutPanel(options: [.credits: credits])
    }
}
