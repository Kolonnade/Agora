// Agora in the real Safari on an iPhone Simulator, with the real
// on-screen keyboard: sign in, open a room from the menu, type, send.
//
// Run only inside a Tart VM, through scripts/ui-test.sh --safari, which
// starts a local Agora, seeds an account and a room, and passes:
//   AGORA_URL       the Agora the Simulator reaches (http://localhost:PORT)
//   AGORA_EMAIL     a seeded account with a password
//   AGORA_PASSWORD
//   AGORA_ROOM      the name of a seeded room with enough messages to scroll
//   AGORA_SHOTS     a folder for screenshots (optional)
// (xcodebuild passes each TEST_RUNNER_<NAME> environment variable to the
// test as <NAME>.)
import XCTest

final class AgoraSafariUITests: XCTestCase {
    let safari = XCUIApplication(bundleIdentifier: "com.apple.mobilesafari")
    var env: [String: String] { ProcessInfo.processInfo.environment }

    func need(_ name: String) throws -> String {
        guard let v = env[name], !v.isEmpty else { throw XCTSkip("\(name) is not set; run through scripts/ui-test.sh --safari") }
        return v
    }

    override func setUp() {
        continueAfterFailure = false
    }

    func shot(_ name: String) {
        let s = XCUIScreen.main.screenshot()
        let a = XCTAttachment(screenshot: s)
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        if let dir = env["AGORA_SHOTS"] {
            try? s.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent(name + ".png"))
        }
    }

    /// Opens a URL in Safari through the test host app.
    func open(_ url: String) {
        let host = XCUIApplication()
        host.launchEnvironment["OPEN_URL"] = url
        host.launch()
        XCTAssertTrue(safari.wait(for: .runningForeground, timeout: 30), "Safari did not open \(url)")
        dismissSafariSheets()
    }

    /// First-run sheets and prompts that would sit over the page. A sheet
    /// can go away on its own between finding its button and tapping it,
    /// and asking a vanished element anything fails the test, so this reads
    /// a snapshot (a thrown error, not a failure) and taps by coordinate.
    func dismissSafariSheets() {
        for label in ["Continue", "Not Now", "Close", "Done"] {
            let b = safari.buttons[label]
            guard b.waitForExistence(timeout: 1), let snap = try? b.snapshot(), snap.isEnabled, !snap.frame.isEmpty else { continue }
            let origin = safari.coordinate(withNormalizedOffset: CGVector(dx: 0, dy: 0))
            origin.withOffset(CGVector(dx: snap.frame.midX, dy: snap.frame.midY)).tap()
        }
    }

    func web() -> XCUIElement { safari.webViews.firstMatch }

    /// Taps a field and types once it really has keyboard focus: a tap can
    /// land before Safari hands the field focus, and typing then fails
    /// ("Neither element nor any descendant has keyboard focus").
    func type(_ text: String, into field: XCUIElement, file: StaticString = #filePath, line: UInt = #line) {
        for _ in 0..<4 {
            field.tap()
            let focused = NSPredicate(format: "hasKeyboardFocus == true")
            if XCTWaiter().wait(for: [expectation(for: focused, evaluatedWith: field)], timeout: 3) == .completed {
                field.typeText(text)
                return
            }
        }
        XCTFail("\(field.label) never got keyboard focus", file: file, line: line)
    }

    func element(_ q: XCUIElementQuery, containing text: String) -> XCUIElement {
        q.matching(NSPredicate(format: "label CONTAINS[c] %@", text)).firstMatch
    }

    func signIn() throws {
        let base = try need("AGORA_URL")
        open(base + "/auth/login")
        let email = web().textFields.matching(NSPredicate(format: "label CONTAINS[c] 'Email'")).firstMatch
        if !email.waitForExistence(timeout: 20) {
            // Already signed in: the app's menu button is there.
            if element(web().links, containing: "Rooms").exists { return }
            shot("signin-missing")
            XCTFail("no sign-in form and no app at \(base)")
        }
        type(try need("AGORA_EMAIL"), into: email)
        let pw = web().secureTextFields.firstMatch
        XCTAssertTrue(pw.waitForExistence(timeout: 5), "no password field")
        type(try need("AGORA_PASSWORD"), into: pw)
        shot("01-signin")
        web().buttons["Sign in with password"].tap()
        // iOS offers to save the password.
        for label in ["Not Now", "Never for This Website"] {
            let b = safari.buttons[label]
            if b.waitForExistence(timeout: 3) { b.tap(); break }
        }
        XCTAssertTrue(element(web().links, containing: "Rooms").waitForExistence(timeout: 20), "did not reach the app after signing in")
    }

    /// The text field and the Send button must be fully above the
    /// keyboard, and the room header still on screen.
    func assertComposerAboveKeyboard(_ step: String, room: String, file: StaticString = #filePath, line: UInt = #line) {
        let kb = safari.keyboards.firstMatch
        XCTAssertTrue(kb.waitForExistence(timeout: 10), "\(step): no on-screen keyboard", file: file, line: line)
        // Let the page settle after the keyboard animation.
        Thread.sleep(forTimeInterval: 1.5)
        let k = kb.frame
        let field = web().textViews.firstMatch.frame
        let send = web().buttons["Send"].frame
        let header = element(web().staticTexts, containing: room).frame
        let screen = XCUIScreen.main.screenshot().image.size
        let detail = "keyboard \(k), field \(field), send \(send), header \(header), screen \(screen)"
        shot(step)
        XCTAssertGreaterThan(field.height, 0, "\(step): composer has no height: \(detail)", file: file, line: line)
        XCTAssertLessThanOrEqual(field.maxY, k.minY + 1, "\(step): the keyboard covers the text being typed: \(detail)", file: file, line: line)
        XCTAssertLessThanOrEqual(send.maxY, k.minY + 1, "\(step): the keyboard covers the Send button: \(detail)", file: file, line: line)
        XCTAssertGreaterThanOrEqual(field.minY, 0, "\(step): the composer is above the top of the screen: \(detail)", file: file, line: line)
        XCTAssertGreaterThanOrEqual(header.minY, 0, "\(step): the room header was pushed off the screen: \(detail)", file: file, line: line)
    }

    func testOpenRoomTypeAndSend() throws {
        let room = try need("AGORA_ROOM")
        try signIn()

        // Into the room through the phone menu.
        element(web().links, containing: "Rooms").tap()
        let link = element(web().links, containing: room)
        XCTAssertTrue(link.waitForExistence(timeout: 10), "room \(room) is not in the menu")
        shot("02-menu")
        link.tap()
        let field = web().textViews.firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 15), "no composer in \(room)")
        XCTAssertTrue(element(web().staticTexts, containing: room).waitForExistence(timeout: 5), "not in \(room)")
        shot("03-room")

        // The keyboard opens, and typing several lines grows the composer;
        // it must stay above the keyboard throughout.
        let text = "Hello from Safari on iPhone \(Int(Date().timeIntervalSince1970))"
        type(text, into: field)
        assertComposerAboveKeyboard("05-typed", room: room)
        field.typeText("\nsecond line\nthird line")
        assertComposerAboveKeyboard("06-three-lines", room: room)

        // Send, and the message shows up in the room.
        web().buttons["Send"].tap()
        let sent = element(web().staticTexts, containing: text)
        XCTAssertTrue(sent.waitForExistence(timeout: 15), "the sent message did not appear")
        shot("07-sent")
        XCTAssertFalse(((field.value as? String) ?? "").contains(text), "the composer was not cleared after sending")
    }

    /// Talks hands-free (0271) and hears the message read (0272). The VM has
    /// no microphone: ui-test.sh's build gives the page a made-up voice.
    func testTalkAndListen() throws {
        let room = try need("AGORA_VOICE_ROOM")
        try signIn()
        element(web().links, containing: "Rooms").tap()
        let link = element(web().links, containing: room)
        XCTAssertTrue(link.waitForExistence(timeout: 10), "room \(room) is not in the menu")
        link.tap()
        // aria-pressed makes these toggles in XCTest's eyes, not buttons.
        let mic = element(web().descendants(matching: .any), containing: "Record a voice message")
        XCTAssertTrue(mic.waitForExistence(timeout: 15), "no microphone in \(room): \(web().debugDescription.suffix(3000))")
        let said = web().staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "안녕하세요"))
        let before = said.count
        mic.tap()
        Thread.sleep(forTimeInterval: 1)
        shot("11-listening")
        // Nothing else is tapped: the pause ends it, and the words are sent.
        let sent = expectation(for: NSPredicate(format: "count > %d", before), evaluatedWith: said)
        if XCTWaiter().wait(for: [sent], timeout: 30) != .completed {
            shot("12-not-sent")
            XCTFail("what was said did not become a message")
        }
        shot("12-said")
        let listen = element(web().descendants(matching: .any), containing: "Read this message aloud")
        XCTAssertTrue(listen.waitForExistence(timeout: 10), "no Listen button")
        listen.tap()
        Thread.sleep(forTimeInterval: 0.3)
        print("Listen after the tap: \(listen.debugDescription.prefix(400))")
        shot("13-reading")
        // ui-test.sh then checks that the stand-in was asked to say it.
        Thread.sleep(forTimeInterval: 3)
        shot("14-read")
    }
}
