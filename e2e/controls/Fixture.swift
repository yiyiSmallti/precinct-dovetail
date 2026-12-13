import AppKit

let app = NSApplication.shared
app.setActivationPolicy(.regular)
let window = NSWindow(contentRect: NSRect(x: 110, y: 150, width: 320, height: 130),
                      styleMask: [.titled, .closable], backing: .buffered, defer: false)
window.title = "Alcove Test Fixture"
let field = NSTextField(frame: NSRect(x: 16, y: 70, width: 284, height: 28))
field.stringValue = "AlcoveFixture"
field.setAccessibilityLabel("Test field")
window.contentView!.addSubview(field)
let check = NSButton(checkboxWithTitle: "Alcove Checkbox", target: nil, action: nil)
check.frame = NSRect(x: 16, y: 20, width: 260, height: 24)
window.contentView!.addSubview(check)

class Watcher: NSObject {
    @objc func toggled(_ sender: NSButton) {
        if sender.state == .on {
            FileHandle.standardOutput.write(Data("checked\n".utf8))
        }
    }
}
let watcher = Watcher()
check.target = watcher
check.action = #selector(Watcher.toggled(_:))
window.orderBack(nil)
FileHandle.standardOutput.write(Data("ready\n".utf8))
DispatchQueue.main.asyncAfter(deadline: .now() + 20) { exit(0) }
app.run()
