import Testing
@testable import CharmBakCore

@Test func releaseVersionOrder() {
    #expect(ReleaseVersion.newer("0.9.0", than: "0.8.0"))
    #expect(ReleaseVersion.newer("0.10.0", than: "0.9.1"))
    #expect(ReleaseVersion.newer("0.8.1", than: "0.8"))
    #expect(!ReleaseVersion.newer("0.8.0", than: "0.8.0"))
    #expect(!ReleaseVersion.newer("0.8", than: "0.8.0"))
    #expect(!ReleaseVersion.newer("0.7.9", than: "0.8.0"))
    #expect(!ReleaseVersion.newer("dev", than: "0.8.0"))
    #expect(!ReleaseVersion.newer("0.9.0", than: "dev"))
    #expect(!ReleaseVersion.newer("", than: "0.8.0"))
}
