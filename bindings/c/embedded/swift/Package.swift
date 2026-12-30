// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "TailShare",
    products: [.library(name: "TailShare", targets: ["TailShare"])],
    targets: [
        .systemLibrary(name: "TailShareEngine", path: "CShim"),
        .target(name: "TailShare", dependencies: ["TailShareEngine"], path: ".",
                exclude: ["main.swift", "CShim"], sources: ["TailShare.swift"])
    ]
)
