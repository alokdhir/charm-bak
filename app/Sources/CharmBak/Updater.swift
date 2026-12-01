import AppKit
import CharmBakCore
import Foundation
import Security

/// Checks GitHub for a newer release and installs it when asked: the menu
/// shows "Update to 0.9.0…" and a notification says so once per version.
/// Update asks first (what's new, Update or Later); only then does it
/// download the release and check its signature (Developer ID, this app's
/// team, notarized), and restart, at once when nothing is running, else
/// after asking whether the running job should finish first. The swap is done by a small shell script that waits for
/// this app to exit, moves the old bundle to the Trash, moves the new one
/// in and opens it. Only release builds check (Info.plist CharmBakRelease):
/// a build from source never offers to replace itself.
@Observable
@MainActor
final class Updater {
    static let shared = Updater()

    enum Phase: Equatable {
        case idle
        case available(String)
        case downloading(String)
        /// Downloaded and verified, waiting for a restart.
        case ready(String)
        case failed(String, reason: String)
    }

    private(set) var phase: Phase = .idle
    /// Restart as soon as no job is running (the prompt's "when it finishes").
    private(set) var restartWhenIdle = false

    @ObservationIgnored private var zipURL: URL?
    @ObservationIgnored private var notes = ""
    @ObservationIgnored private var staged: URL?
    @ObservationIgnored private var ticker: Timer?

    nonisolated static let repo = "alokdhir/charm-bak"
    private static let checkEvery: TimeInterval = 24 * 60 * 60

    /// Only release builds check by themselves and install; a build from
    /// source checks when asked (Check for Updates) and only reports.
    static var isRelease: Bool { Bundle.main.object(forInfoDictionaryKey: "CharmBakRelease") as? Bool ?? false }

    static var currentVersion: String {
        Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "0"
    }

    func start() {
        guard Self.isRelease else { return }
        Task { await check() }
        ticker = Timer.scheduledTimer(withTimeInterval: Self.checkEvery, repeats: true) { _ in
            Task { @MainActor in await Updater.shared.check() }
        }
    }

    // MARK: Checking

    private struct Release: Decodable {
        struct Asset: Decodable { let name: String; let browser_download_url: URL }
        let tag_name: String
        let body: String?
        let draft: Bool
        let prerelease: Bool
        let assets: [Asset]
    }

    enum CheckResult { case newer(String), latest(String), failed }

    /// Reads the latest release; a newer one shows in the menu, with one
    /// notification per version. Quiet on failure: a scheduled check that
    /// can't reach GitHub isn't worth a word (Check for Updates says it).
    /// A build from source only reports: it never installs.
    @discardableResult
    func check() async -> CheckResult {
        switch phase {
        case .downloading(let v), .ready(let v): return .newer(v)
        default: break
        }
        var req = URLRequest(url: URL(string: "https://api.github.com/repos/\(Self.repo)/releases/latest")!)
        req.setValue("application/vnd.github+json", forHTTPHeaderField: "Accept")
        req.timeoutInterval = 30
        guard let (data, resp) = try? await URLSession.shared.data(for: req),
              (resp as? HTTPURLResponse)?.statusCode == 200,
              let rel = try? JSONDecoder().decode(Release.self, from: data),
              !rel.draft, !rel.prerelease
        else { return .failed }
        let version = rel.tag_name.hasPrefix("v") ? String(rel.tag_name.dropFirst()) : rel.tag_name
        guard ReleaseVersion.newer(version, than: Self.currentVersion),
              let zip = rel.assets.first(where: { $0.name == "charm-bak-\(version).zip" })
        else { return .latest(version) }
        guard Self.isRelease else { return .newer(version) }
        zipURL = zip.browser_download_url
        notes = Self.whatsNew(rel.body ?? "")
        phase = .available(version)
        let key = "updateNotified"
        if UserDefaults.standard.string(forKey: key) != version {
            UserDefaults.standard.set(version, forKey: key)
            Notifier.shared.postUpdate(version: version)
        }
        return .newer(version)
    }

    private(set) var checking = false

    /// The menu's Check for Updates: the same check, and it always answers.
    func checkNow() {
        guard !checking else { return }
        checking = true
        Task {
            let result = await check()
            checking = false
            let alert = NSAlert()
            switch result {
            case .newer where Self.isRelease:
                update()
                return
            case .newer(let v):
                alert.messageText = "charm-bak \(v) is out"
                alert.informativeText = "This copy (\(Self.currentVersion)) was built from source, so it doesn't update itself: git pull, then app/build.sh."
            case .latest:
                PlainNotice.show("charm-bak \(Self.currentVersion) is the latest version.")
                return
            case .failed:
                alert.messageText = "Couldn't check for updates"
                alert.informativeText = "GitHub didn't answer. charm-bak tries again by itself once a day."
            }
            NSApp.activate()
            alert.runModal()
        }
    }

    /// The release notes' first paragraph, when it says what's new (the
    /// install instructions that follow aren't news to someone updating).
    nonisolated static func whatsNew(_ body: String) -> String {
        let first = body.components(separatedBy: "\n\n").first?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return first.hasPrefix("Download ") ? "" : first
    }

    /// --update-test: download and verify the latest release, whatever
    /// its version, and say how it went.
    nonisolated static func selfTest() -> Int32 {
        func say(_ s: String) { FileHandle.standardError.write(Data((s + "\n").utf8)) }
        let done = DispatchSemaphore(value: 0)
        nonisolated(unsafe) var status: Int32 = 1
        Task.detached {
            defer { done.signal() }
            say("checking \(repo)…")
            do {
                let (data, _) = try await URLSession.shared.data(from: URL(string: "https://api.github.com/repos/\(repo)/releases/latest")!)
                let rel = try JSONDecoder().decode(Release.self, from: data)
                let version = rel.tag_name.hasPrefix("v") ? String(rel.tag_name.dropFirst()) : rel.tag_name
                guard let zip = rel.assets.first(where: { $0.name == "charm-bak-\(version).zip" }) else {
                    say("no charm-bak-\(version).zip in the release"); return
                }
                say("latest \(version), team \(ownTeam() ?? "none"), news: \(whatsNew(rel.body ?? ""))")
                let app = try await fetchAndVerify(zip.browser_download_url, version: version)
                say("verified: \(app.path)")
                status = 0
            } catch {
                say("failed: \((error as? UpdateError)?.message ?? "\(error)")")
            }
        }
        done.wait()
        return status
    }

    // MARK: Updating

    /// The menu's, the notification's and Check for Updates' Update: asks
    /// before anything is downloaded, then downloads, verifies and restarts.
    func update() {
        switch phase {
        case .available(let v):
            guard confirm(v) else { return }
            Task { await download(v) }
        case .failed(let v, _):
            Task { await download(v) } // Try again: already said yes
        case .ready(let v):
            finish(v)
        default:
            break
        }
    }

    /// "charm-bak X is available": Update or Later. Nothing is downloaded
    /// before Update.
    private func confirm(_ version: String) -> Bool {
        let alert = NSAlert()
        alert.messageText = "charm-bak \(version) is available"
        alert.informativeText = (notes.isEmpty ? "" : notes + "\n\n")
            + "You have \(Self.currentVersion). Updating downloads it and restarts charm-bak."
        alert.addButton(withTitle: "Update")
        alert.addButton(withTitle: "Later")
        NSApp.activate()
        return alert.runModal() == .alertFirstButtonReturn
    }

    private func download(_ version: String) async {
        guard let zipURL else { return }
        phase = .downloading(version)
        do {
            let app = try await Task.detached { try await Self.fetchAndVerify(zipURL, version: version) }.value
            staged = app
            phase = .ready(version)
            finish(version)
        } catch {
            phase = .failed(version, reason: (error as? UpdateError)?.message ?? error.localizedDescription)
        }
    }

    struct UpdateError: Error { let message: String }

    /// Downloads the zip, unpacks it and checks the app inside: intact,
    /// signed with a Developer ID by this app's team, notarized, and the
    /// version it claims. Returns the unpacked app.
    /// Where an update is downloaded and unpacked; removed once it's installed.
    nonisolated static let cacheDir = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask)[0]
        .appending(path: "io.github.alokdhir.charm-bak/update")

    nonisolated static func fetchAndVerify(_ url: URL, version: String) async throws -> URL {
        let dir = cacheDir
        try? FileManager.default.removeItem(at: dir)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (tmp, resp) = try await URLSession.shared.download(from: url)
        guard (resp as? HTTPURLResponse)?.statusCode == 200 else {
            throw UpdateError(message: "the download failed (\((resp as? HTTPURLResponse)?.statusCode ?? 0))")
        }
        let zip = dir.appending(path: "charm-bak-\(version).zip")
        try FileManager.default.moveItem(at: tmp, to: zip)
        guard run("/usr/bin/ditto", ["-x", "-k", zip.path, dir.path]) == 0 else {
            throw UpdateError(message: "couldn't unpack the download")
        }
        let app = dir.appending(path: "charm-bak.app")
        try verify(app, version: version)
        return app
    }

    nonisolated static func verify(_ app: URL, version: String) throws {
        guard let team = ownTeam() else {
            throw UpdateError(message: "this copy of charm-bak isn't signed by a team, so there's nothing to check the update against")
        }
        // Developer ID (the intermediate's and the leaf's Apple OIDs), this
        // team, this bundle ID; every architecture and nested binary.
        let requirement = """
            anchor apple generic and identifier "io.github.alokdhir.charm-bak" \
            and certificate 1[field.1.2.840.113635.100.6.2.6] exists \
            and certificate leaf[field.1.2.840.113635.100.6.1.13] exists \
            and certificate leaf[subject.OU] = "\(team)"
            """
        var code: SecStaticCode?
        var req: SecRequirement?
        guard SecStaticCodeCreateWithPath(app as CFURL, [], &code) == errSecSuccess, let code,
              SecRequirementCreateWithString(requirement as CFString, [], &req) == errSecSuccess, let req
        else { throw UpdateError(message: "couldn't read the update's signature") }
        let flags = SecCSFlags(rawValue: kSecCSCheckAllArchitectures | kSecCSStrictValidate | kSecCSCheckNestedCode)
        guard SecStaticCodeCheckValidity(code, flags, req) == errSecSuccess else {
            throw UpdateError(message: "the update isn't signed by charm-bak's developer")
        }
        guard run("/usr/sbin/spctl", ["--assess", "--type", "execute", app.path]) == 0 else {
            throw UpdateError(message: "the update isn't notarized by Apple")
        }
        let info = NSDictionary(contentsOf: app.appending(path: "Contents/Info.plist"))
        guard info?["CFBundleShortVersionString"] as? String == version else {
            throw UpdateError(message: "the download isn't version \(version)")
        }
    }

    /// The team that signed this running app.
    nonisolated static func ownTeam() -> String? {
        var code: SecStaticCode?
        var info: CFDictionary?
        guard SecStaticCodeCreateWithPath(Bundle.main.bundleURL as CFURL, [], &code) == errSecSuccess, let code,
              SecCodeCopySigningInformation(code, SecCSFlags(rawValue: kSecCSSigningInformation), &info) == errSecSuccess
        else { return nil }
        return (info as? [String: Any])?[kSecCodeInfoTeamIdentifier as String] as? String
    }

    @discardableResult
    nonisolated static func run(_ tool: String, _ args: [String]) -> Int32 {
        let p = Process()
        p.executableURL = URL(filePath: tool)
        p.arguments = args
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        do { try p.run() } catch { return -1 }
        p.waitUntilExit()
        return p.terminationStatus
    }

    // MARK: Restarting

    /// What's running now, for the prompt ("A backup of home is running"),
    /// or nil when nothing is. Set by AppModel from the daemon's status.
    var busy: String?

    /// Downloaded and verified, and Update already said yes: restarts at
    /// once when nothing is running; otherwise asks whether the job should
    /// finish first (or Later: installed when the app quits).
    private func finish(_ version: String) {
        guard let busy else { return restart() }
        let alert = NSAlert()
        alert.messageText = "charm-bak \(version) is ready"
        alert.informativeText = busy
        alert.addButton(withTitle: "Restart When It Finishes")
        alert.addButton(withTitle: "Restart Now")
        alert.addButton(withTitle: "Later")
        NSApp.activate()
        switch alert.runModal() {
        case .alertFirstButtonReturn: restartWhenIdle = true
        case .alertSecondButtonReturn: restart()
        default: break
        }
    }

    /// Called by AppModel after each refresh.
    func jobsChanged() {
        if restartWhenIdle && busy == nil { restart() }
    }

    /// Where the running app lives, if it can be replaced there.
    private func installTarget() -> URL? {
        let app = Bundle.main.bundleURL
        // Run from a quarantined download, macOS runs a read-only copy.
        if app.path.contains("/AppTranslocation/") { return nil }
        return FileManager.default.isWritableFile(atPath: app.deletingLastPathComponent().path) ? app : nil
    }

    func restart() {
        guard case .ready(let v) = phase else { return }
        guard Self.isRelease else {
            phase = .failed(v, reason: "this is a build from source; it only checks, never installs")
            restartWhenIdle = false
            return
        }
        guard installTarget() != nil else {
            phase = .failed(v, reason: "charm-bak can't replace itself where it is; move it to Applications first")
            restartWhenIdle = false
            return
        }
        swapOnExit(reopen: true)
        NSApp.terminate(nil)
    }

    /// From applicationWillTerminate: a verified update waiting for "Later"
    /// goes in now, without reopening.
    func installOnQuit() {
        guard case .ready = phase, Self.isRelease, installTarget() != nil else { return }
        swapOnExit(reopen: false)
    }

    private var swapping = false

    /// Starts the script that swaps the bundles once this app has exited.
    private func swapOnExit(reopen: Bool) {
        guard !swapping, let staged, let target = installTarget() else { return }
        swapping = true
        let trash = FileManager.default.homeDirectoryForCurrentUser
            .appending(path: ".Trash/charm-bak \(Self.currentVersion) \(Int(Date().timeIntervalSince1970)).app")
        let script = """
            while kill -0 "$1" 2>/dev/null; do sleep 0.2; done
            mv "$2" "$4" || exit 1
            if mv "$3" "$2"; then rm -rf "$6"; else mv "$4" "$2"; fi
            [ "$5" = 1 ] && open "$2"
            exit 0
            """
        let p = Process()
        p.executableURL = URL(filePath: "/bin/sh")
        p.arguments = ["-c", script, "charm-bak-update", String(getpid()), target.path, staged.path, trash.path, reopen ? "1" : "0", Self.cacheDir.path]
        p.standardInput = FileHandle.nullDevice
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        try? p.run()
    }
}
