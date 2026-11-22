// The UI tests' launcher. XCUITest can't type into Safari's address bar
// reliably across iOS versions, so the test launches this app with
// OPEN_URL set, and the app hands the URL to Safari.
import SwiftUI

@main
struct AgoraTestHost: App {
    var body: some Scene {
        WindowGroup {
            Text("Agora Test Host")
                .task {
                    if let s = ProcessInfo.processInfo.environment["OPEN_URL"], let url = URL(string: s) {
                        await UIApplication.shared.open(url)
                    }
                }
        }
    }
}
