// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The color a server is known by, everywhere in the app.
enum Tone: String, CaseIterable, Codable, Identifiable {
    case orange, blue, purple, teal, silver
    var id: String { rawValue }

    var name: String {
        switch self {
        case .orange: "Orange"
        case .blue: "Blue"
        case .purple: "Purple"
        case .teal: "Teal"
        case .silver: "Silver"
        }
    }

    /// For lines and signs in this color.
    var ink: Color {
        switch self {
        case .orange: Ink.accent
        case .blue: Ink.blue
        case .purple: Ink.purple
        case .teal: Ink.green
        case .silver: Ink.text2
        }
    }

    /// From the light on its edges to its shadow, and the glow between its trays.
    fileprivate var metal: (light: Color, bright: Color, base: Color, deep: Color, glow: Color) {
        switch self {
        case .orange: (Color(hex: 0xFFF3E2), Color(hex: 0xFFC179), Color(hex: 0xD27738), Color(hex: 0x75331E), Color(hex: 0xFF8636))
        case .blue: (Color(hex: 0xDCF6FF), Color(hex: 0x99D9FF), Color(hex: 0x4384CF), Color(hex: 0x203F76), Color(hex: 0x54BFFF))
        case .purple: (Color(hex: 0xEDEBFF), Color(hex: 0xC3AEFF), Color(hex: 0x896DEA), Color(hex: 0x402C77), Color(hex: 0xA680FF))
        case .teal: (Color(hex: 0xDCFFF6), Color(hex: 0x77E4D0), Color(hex: 0x299E98), Color(hex: 0x16555B), Color(hex: 0x42FFCE))
        case .silver: (Color(hex: 0xFAFAFF), Color(hex: 0xC7D1E4), Color(hex: 0x818FA7), Color(hex: 0x414959), Color(hex: 0xFF9554))
        }
    }

    var glow: Color { metal.glow }

    /// What a server gets before somebody chooses: by what its name says it does,
    /// and otherwise always the same one for the same name.
    static func usual(for name: String) -> Tone {
        let words = name.lowercased().split { !$0.isLetter }.map(String.init)
        func says(_ known: String...) -> Bool { words.contains { word in known.contains { word.hasPrefix($0) } } }
        if says("db", "data", "sql", "postgres", "pg", "mysql", "maria", "mongo") { return .orange }
        if says("web", "www", "app", "front", "api", "proxy", "nginx", "edge") { return .blue }
        if says("build", "ci", "runner", "worker", "queue", "job") { return .purple }
        if says("cache", "redis", "mail", "search", "log", "monitor") { return .teal }
        if says("backup", "store", "storage", "nas", "file", "vault") { return .silver }
        return allCases[name.unicodeScalars.reduce(0) { ($0 &* 31 &+ Int($1.value)) & 0xFFFF } % allCases.count]
    }
}

/// A server as a thing: machined trays with a light between them. The same one
/// stands for the same server on every page.
struct Machine: View {
    var tone: Tone
    var width: CGFloat = 64
    var trays = 2
    /// A server that cannot be reached is dark.
    var lit = true
    /// Light on the ground around it, for the large ones.
    var glows = false

    var body: some View {
        MachinePictures.picture(tone: tone, trays: trays, lit: lit).resizable().interpolation(.high).aspectRatio(contentMode: .fit)
            .frame(width: width)
            .shadow(color: .black.opacity(0.28), radius: width * 0.05, y: width * 0.05)
            .shadow(color: glows && lit ? tone.glow.opacity(0.42) : .clear, radius: width * 0.13, y: width * 0.05)
            .accessibilityHidden(true)
    }
}

/// Every kind of machine is drawn once and then used as a picture, so that a
/// list of hundreds costs nothing.
@MainActor private enum MachinePictures {
    private static var drawn: [String: Image] = [:]

    static func picture(tone: Tone, trays: Int, lit: Bool) -> Image {
        let key = "\(tone.rawValue)\(trays)\(lit)"
        if let known = drawn[key] { return known }
        let size = CGSize(width: 200, height: 95 + 31 * CGFloat(trays))
        let renderer = ImageRenderer(content: Canvas { context, _ in draw(in: context, tone: tone, trays: trays, lit: lit) }.frame(width: size.width, height: size.height))
        renderer.scale = 3
        guard let picture = renderer.nsImage else { return Image(systemName: "server.rack") }
        let image = Image(nsImage: picture)
        drawn[key] = image
        return image
    }

    private static let shadow = Path(svg: "M13 51v24q0 6 9 9l83 33q10 4 19-1l58-33q6-3 6-9V48")
    private static let shell = Path(svg: "M7 43v24q0 8 9 12l86 34q11 5 22-1l62-35q7-4 7-11V41")
    private static let foot = Path(svg: "M7 62q0 9 9 13l86 34q11 5 22-1l62-35q7-4 7-10")
    private static let front = Path(svg: "M8 46v17q0 5 8 9l83 33q8 4 12 3V68")
    private static let seam = Path(svg: "M8 45q1 6 9 9l87 34q8 4 18-1l60-34")
    private static let lid = Path(svg: "M14 36 76 6q9-5 21-1l87 29q17 6 1 15l-62 35q-10 5-21 1L16 51Q-1 44 14 36Z")
    private static let mark = Path(svg: "M0 0h38l-5 8H-5Zm-7 12h30l-5 8h-30Zm-8 12H8l-5 8h-23Z")

    private static func draw(in context: GraphicsContext, tone: Tone, trays: Int, lit: Bool) {
        let metal = tone.metal
        func across(_ colors: [Color], _ path: Path, down: CGFloat = 0, right: CGFloat = 1) -> GraphicsContext.Shading {
            let box = path.boundingRect
            return .linearGradient(Gradient(colors: colors), startPoint: box.origin, endPoint: CGPoint(x: box.minX + box.width * right, y: box.minY + box.height * down))
        }
        for tray in stride(from: trays - 1, through: 0, by: -1) {
            var part = context
            part.translateBy(x: 0, y: CGFloat(tray) * 31)
            part.fill(shadow, with: .color(Color(hex: 0x080D18)))
            part.fill(shell, with: across([metal.base, metal.bright, metal.base, metal.base, metal.deep, metal.deep, Color(hex: 0x101326)], shell))
            part.stroke(foot, with: .color(metal.light.opacity(0.28)), lineWidth: 1)
            part.drawLayer { $0.opacity = 0.36; $0.fill(front, with: across([metal.bright, metal.base, metal.deep], front, down: 1, right: 0)) }
            if tray > 0, lit {
                part.drawLayer { $0.addFilter(.blur(radius: 3)); $0.stroke(seam, with: .color(metal.glow), lineWidth: 4) }
                part.stroke(seam, with: across([metal.bright, metal.light, metal.bright, metal.glow], seam), lineWidth: 2)
            }
            var slot = part
            slot.concatenate(CGAffineTransform(a: 1, b: 0.396, c: 0, d: 1, tx: 16, ty: 57))
            slot.fill(Path(roundedRect: CGRect(x: 0, y: 0, width: 83, height: 13), cornerRadius: 5), with: .color(metal.light.opacity(0.52)))
            let opening = Path(roundedRect: CGRect(x: 0, y: -1, width: 83, height: 13), cornerRadius: 5)
            slot.fill(opening, with: across([Color(hex: 0x171D29), Color(hex: 0x101119), Color(hex: 0x262530)], opening, down: 1, right: 0))
            if lit {
                slot.fill(Path(ellipseIn: CGRect(x: 67.6, y: 2.6, width: 4.8, height: 4.8)), with: .color(Color(hex: 0x68FFD1)))
                slot.fill(Path(ellipseIn: CGRect(x: 74.6, y: 2.6, width: 4.8, height: 4.8)), with: .color(metal.glow))
            }
            var vents = part
            vents.concatenate(CGAffineTransform(a: 1, b: -0.564, c: 0, d: 1, tx: 128, ty: 89))
            for x in stride(from: CGFloat(0), to: 58, by: 4) {
                vents.stroke(Path { $0.move(to: CGPoint(x: x, y: 0)); $0.addLine(to: CGPoint(x: x, y: 11)) }, with: .color(Color(hex: 0x090E1B)), style: StrokeStyle(lineWidth: 2.2, lineCap: .round))
            }
        }
        context.fill(lid, with: across([metal.light, metal.bright, metal.base], lid, down: 1))
        context.stroke(lid, with: .color(metal.light), lineWidth: 1.5)
        var sign = context
        sign.concatenate(CGAffineTransform(a: 1, b: 0.38, c: -0.94, d: 0.52, tx: 100, ty: 29))
        sign.fill(mark, with: .color(metal.deep.opacity(0.55)))
        if !lit {
            // Without power: the same thing, with the color gone out of it.
            context.drawLayer { $0.blendMode = .sourceAtop; $0.fill(Path(CGRect(x: 0, y: 0, width: 200, height: 95 + 31 * CGFloat(trays))), with: .color(Color(hex: 0x2A3040, opacity: 0.62))) }
        }
    }
}

extension Path {
    /// The path language of SVG, as far as the pictures of the app use it.
    init(svg text: String) {
        self.init()
        var numbers: [CGFloat] = [], command: Character = " ", at = CGPoint.zero, start = CGPoint.zero
        var path = Path()

        func run() {
            let relative = command.isLowercase, count: Int
            switch Character(command.lowercased()) {
            case "m", "l": count = 2
            case "h", "v": count = 1
            case "q": count = 4
            case "c": count = 6
            case "z": path.closeSubpath(); at = start; numbers = []; command = " "; return
            default: numbers = []; return
            }
            let base = { relative ? at : .zero }
            while numbers.count >= count {
                let n = Array(numbers.prefix(count)); numbers.removeFirst(count)
                let from = base()
                func point(_ i: Int) -> CGPoint { CGPoint(x: from.x + n[i], y: from.y + n[i + 1]) }
                switch Character(command.lowercased()) {
                case "m": at = point(0); start = at; path.move(to: at); command = relative ? "l" : "L"
                case "l": at = point(0); path.addLine(to: at)
                case "h": at.x = from.x + n[0]; path.addLine(to: at)
                case "v": at.y = from.y + n[0]; path.addLine(to: at)
                case "q": let end = point(2); path.addQuadCurve(to: end, control: point(0)); at = end
                default: let end = point(4); path.addCurve(to: end, control1: point(0), control2: point(2)); at = end
                }
            }
        }

        var number = ""
        func finish() { if let value = Double(number) { numbers.append(CGFloat(value)) }; number = "" }
        for character in text {
            if character.isLetter {
                finish(); run()
                command = character
                if command == "z" || command == "Z" { run() }
            } else if character == "-" || (character == "." && number.contains(".")) {
                finish(); number = String(character)
            } else if character.isNumber || character == "." {
                number.append(character)
            } else {
                finish()
            }
        }
        finish(); run()
        self = path
    }
}
