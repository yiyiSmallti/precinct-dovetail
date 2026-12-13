import AppKit

// Only identify a running app and ask the person at this Mac. The helper
// never captures the display or posts input. Cua owns both operations.
@main struct Consent {
    @MainActor static func main() throws {
        guard CommandLine.arguments.count == 3 else { exit(2) }
        let query = CommandLine.arguments[1]
        let apps = NSWorkspace.shared.runningApplications.filter { candidate in
            guard let bundle = candidate.bundleIdentifier, !bundle.isEmpty,
                  candidate.activationPolicy == .regular, !candidate.isTerminated else { return false }
            let names = [candidate.localizedName, candidate.bundleURL?.deletingPathExtension().lastPathComponent,
                         bundle, String(candidate.processIdentifier)]
            return names.compactMap { $0 }.contains { $0.caseInsensitiveCompare(query) == .orderedSame }
        }
        guard apps.count == 1, let app = apps.first, let bundle = app.bundleIdentifier,
              let path = app.bundleURL?.path, !path.unicodeScalars.contains(where: CharacterSet.controlCharacters.contains)
        else { exit(3) }
        NSApplication.shared.setActivationPolicy(.accessory)
        let panel = NSAlert()
        panel.messageText = "允许 Alcove 在 5 分钟内操作这个应用？"
        let mode = CommandLine.arguments[2] == "foreground" ? "允许切到前台操作。" : "仅限后台操作。"
        panel.informativeText = "\(path)\n\(bundle) · PID \(app.processIdentifier)\n\n允许读取窗口内容、截图和键鼠操作。控件和截图会发送给当前模型。\(mode)可在 Alcove 中停止任务。"
        panel.addButton(withTitle: "拒绝")
        panel.addButton(withTitle: "允许")
        panel.alertStyle = .warning
        NSApplication.shared.activate(ignoringOtherApps: true)
        let approved = panel.runModal() == .alertSecondButtonReturn && !app.isTerminated
        let reply: [String: Any] = ["approved": approved, "pid": app.processIdentifier, "bundle_id": bundle]
        FileHandle.standardOutput.write(try JSONSerialization.data(withJSONObject: reply))
    }
}
