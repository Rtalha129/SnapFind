// swift-tools-version: 5.10

import PackageDescription

let package = Package(
    name: "SnapFindUI",
    platforms: [
        .macOS(.v14),
    ],
    products: [
        .library(name: "SnapFindCore", targets: ["SnapFindCore"]),
        .executable(name: "SnapFindUI", targets: ["SnapFindUI"]),
    ],
    targets: [
        .target(
            name: "SnapFindCore",
            dependencies: []
        ),
        .executableTarget(
            name: "SnapFindUI",
            dependencies: ["SnapFindCore"]
        ),
        .testTarget(
            name: "SnapFindCoreTests",
            dependencies: ["SnapFindCore"]
        ),
    ]
)
