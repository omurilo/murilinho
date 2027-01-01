import CryptoKit
import Foundation
import Security

struct EscutaError: LocalizedError {
    let errorDescription: String?
    init(_ message: String) { errorDescription = message }
}

enum Track: String, Codable, CaseIterable {
    case app = "Reunião"
    case mic = "Microfone"
}

func stamp(_ seconds: Double) -> String {
    let n = max(0, Int(seconds))
    return String(format: "%02d:%02d:%02d", n / 3600, n / 60 % 60, n % 60)
}

struct Phrase: Codable, Identifiable {
    var id = UUID()
    let track: Track
    let start: Double
    let end: Double
    let text: String
    var line: String { "[\(stamp(start))] \(track.rawValue) — \(text)" }
}

struct Chunk: Codable {
    let track: Track
    let start: Double
    let samples: Int
    var end: Double { start + Double(samples) / 16000 }
}

struct Recording: Codable {
    let created: Date
    let source: String
    var phrases = [Phrase]()
    var chunks = [Chunk]()
    var closed = false
    var revision: String?
    var transcript: String {
        phrases.sorted { $0.start < $1.start }.map(\.line).joined(separator: "\n")
    }
}

enum Keyring {
    static func localKey(create: Bool) throws -> SymmetricKey {
        try material("archive-v1", create: create)
    }

    static func signer() throws -> Curve25519.Signing.PrivateKey {
        let seed = try material("signature-ed25519-v1", create: true)
        return try Curve25519.Signing.PrivateKey(rawRepresentation: seed.withUnsafeBytes { Data($0) })
    }

    private static func material(_ account: String, create: Bool) throws -> SymmetricKey {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: "dev.murilinho.escuta",
            kSecAttrAccount as String: account,
        ]
        var lookup = query
        lookup[kSecReturnData as String] = true
        var item: CFTypeRef?
        let result = SecItemCopyMatching(lookup as CFDictionary, &item)
        if result == errSecSuccess, let bytes = item as? Data, bytes.count == 32 {
            return SymmetricKey(data: bytes)
        }
        guard create, result == errSecItemNotFound else {
            throw EscutaError("Não consegui abrir a chave desta instalação nas Chaves do Mac.")
        }
        let key = SymmetricKey(size: .bits256)
        var add = query
        add[kSecValueData as String] = key.withUnsafeBytes { Data($0) }
        add[kSecAttrAccessible as String] = kSecAttrAccessibleWhenUnlockedThisDeviceOnly
        guard SecItemAdd(add as CFDictionary, nil) == errSecSuccess else {
            throw EscutaError("Não foi possível guardar a chave de gravação no Mac.")
        }
        return key
    }
}

// Each segment is sealed before touching disk. Bind the index, segment and
// session ID so copying a valid blob into another slot fails authentication.
struct Archive {
    let url: URL
    private let key: SymmetricKey

    init(url: URL, key: SymmetricKey) throws {
        guard UUID(uuidString: url.lastPathComponent) != nil,
            try url.resourceValues(forKeys: [.isSymbolicLinkKey]).isSymbolicLink != true
        else { throw EscutaError("Pasta de sessão inválida.") }
        self.url = url
        self.key = key
    }

    static func create(in folder: URL, key: SymmetricKey) throws -> Archive {
        let url = folder.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(
            at: url, withIntermediateDirectories: false,
            attributes: [.posixPermissions: 0o700])
        return try Archive(url: url, key: key)
    }

    private func aad(_ name: String) -> Data {
        Data("escuta-v1/\(url.lastPathComponent)/\(name)".utf8)
    }

    private func write(_ bytes: Data, _ name: String) throws {
        let box = try AES.GCM.seal(bytes, using: key, authenticating: aad(name))
        guard let data = box.combined else { throw EscutaError("Falha ao proteger a sessão.") }
        try data.write(to: url.appendingPathComponent(name), options: .atomic)
    }

    func authenticated(_ name: String) throws -> (sealed: Data, plain: Data) {
        let file = url.appendingPathComponent(name)
        let info = try file.resourceValues(forKeys: [.isRegularFileKey, .isSymbolicLinkKey, .fileSizeKey])
        guard info.isRegularFile == true, info.isSymbolicLink != true,
            (info.fileSize ?? 0) <= 64 * 1024 * 1024
        else { throw EscutaError("Parte da sessão indisponível.") }
        let sealed = try Data(contentsOf: file)
        let box = try AES.GCM.SealedBox(combined: sealed)
        return (sealed, try AES.GCM.open(box, using: key, authenticating: aad(name)))
    }

    private func read(_ name: String) throws -> Data {
        try authenticated(name).plain
    }

    func save(_ recording: Recording) throws { try write(JSONEncoder().encode(recording), "index.mes") }
    func load() throws -> Recording { try JSONDecoder().decode(Recording.self, from: read("index.mes")) }

    func store(_ pcm: [Float], at index: Int) throws {
        let samples = pcm.map { Int16(clamping: Int(max(-1, min(1, $0)) * 32767)) }
        let bytes = samples.withUnsafeBytes { Data($0) }
        try write((bytes as NSData).compressed(using: .lzfse) as Data, "\(index).mes")
    }

    func excerpt(_ phrase: Phrase, in recording: Recording) throws -> [Float] {
        let begin = max(0, phrase.start - 0.25)
        let end = min(phrase.end + 0.35, begin + 60)
        var audio = [Float](repeating: 0, count: max(0, Int((end - begin) * 16000)))
        for (index, part) in recording.chunks.enumerated()
        where part.track == phrase.track && part.start < end && part.end > begin {
            let data = try (read("\(index).mes") as NSData).decompressed(using: .lzfse) as Data
            guard data.count == part.samples * 2 else { throw EscutaError("Trecho de áudio incompleto.") }
            let offset = Int(((part.start - begin) * 16000).rounded())
            data.withUnsafeBytes { raw in
                for i in 0..<part.samples where audio.indices.contains(i + offset) {
                    audio[i + offset] =
                        Float(raw.loadUnaligned(fromByteOffset: 2 * i, as: Int16.self)) / 32767
                }
            }
        }
        return audio
    }
}
