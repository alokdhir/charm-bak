import AppKit

/// A small modal window: the app's icon, one line of plain text and OK,
/// everything centered (an NSAlert keeps its icon at the left and its title
/// bold).
@MainActor
enum PlainNotice {
    static func show(_ text: String, icon: NSImage = NSApp.applicationIconImage) {
        let panel = EscPanel(contentRect: NSRect(x: 0, y: 0, width: 260, height: 10),
                            styleMask: [.titled, .fullSizeContentView], backing: .buffered, defer: false)
        panel.titlebarAppearsTransparent = true
        panel.titleVisibility = .hidden
        for b in [NSWindow.ButtonType.closeButton, .miniaturizeButton, .zoomButton] {
            panel.standardWindowButton(b)?.isHidden = true
        }
        let image = NSImageView(image: icon)
        image.imageScaling = .scaleProportionallyUpOrDown
        let label = NSTextField(wrappingLabelWithString: text)
        label.alignment = .center
        label.preferredMaxLayoutWidth = 212
        let ok = NSButton(title: "OK", target: nil, action: nil)
        ok.keyEquivalent = "\r"
        ok.controlSize = .large
        let stack = NSStackView(views: [image, label, ok])
        stack.orientation = .vertical
        stack.alignment = .centerX
        stack.spacing = 14
        stack.setCustomSpacing(20, after: label)
        stack.edgeInsets = NSEdgeInsets(top: 28, left: 24, bottom: 20, right: 24)
        stack.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            image.widthAnchor.constraint(equalToConstant: 64),
            image.heightAnchor.constraint(equalToConstant: 64),
            ok.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -48),
            stack.widthAnchor.constraint(equalToConstant: 260),
        ])
        panel.contentView = stack
        panel.setContentSize(stack.fittingSize)
        panel.center()
        let stop = Stopper(panel)
        ok.target = stop
        ok.action = #selector(Stopper.stop)
        NSApp.activate()
        NSApp.runModal(for: panel)
        panel.orderOut(nil)
    }

    private final class EscPanel: NSPanel {
        override func cancelOperation(_ sender: Any?) { NSApp.stopModal() }
    }

    private final class Stopper: NSObject {
        let panel: NSPanel
        init(_ panel: NSPanel) { self.panel = panel }
        @MainActor @objc func stop() { NSApp.stopModal() }
    }
}
