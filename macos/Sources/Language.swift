import Foundation

enum Language: String, CaseIterable {
    case system, en, ru

    static let store: UserDefaults = {
        // A signed Share extension and its host can only share the App Group.
        if let group = Bundle.main.object(forInfoDictionaryKey: "TailShareGroup") as? String,
           let suite = UserDefaults(suiteName: group) { return suite }
        return .standard
    }()
    private static let key = "TailShare.Language"
    static func read(from defaults: UserDefaults = store) -> Language {
        Language(rawValue: defaults.string(forKey: key) ?? "") ?? .system
    }
    func save(to defaults: UserDefaults = store) { defaults.set(rawValue, forKey: Self.key) }

    // Only the UI changes this preference. The transport always speaks the same protocol.
    static var current = read()
    func resolved(_ preferred: String?) -> Language {
        guard self == .system else { return self }
        let code = preferred?.prefix { $0 != "-" && $0 != "_" }.lowercased()
        return code == "ru" ? .ru : .en
    }
    private static let preferred = Locale.preferredLanguages.first
    static var effective: Language { current.resolved(preferred) }
    static var locale: Locale { Locale(identifier: effective.rawValue) }
    var title: String {
        switch self {
        case .system: return L("System", "Системный")
        case .en: return "English"
        case .ru: return "Русский"
        }
    }
}

func L(_ en: @autoclosure () -> String, _ ru: @autoclosure () -> String) -> String {
    Language.effective == .ru ? ru() : en()
}

// Status and result rows may outlive a language change. Never apply translations
// to the actual payload, peer name, file name or wire values.
struct Notice {
    let en, ru: String
    init(_ en: String, _ ru: String) { self.en = en; self.ru = ru }
    var text: String { L(en, ru) }
}

func byteLabel(_ size: Int64) -> String {
    size.formatted(.byteCount(style: .file).locale(Language.locale))
}
