import AVFoundation
import CryptoKit
import Foundation

@main struct Tests {
    static func main() throws {
        let model = try Model(URL(fileURLWithPath: CommandLine.arguments[1]))
        let file = try AVAudioFile(forReading: URL(fileURLWithPath: CommandLine.arguments[2]))
        let converter = Mono()
        let input = AVAudioPCMBuffer(pcmFormat: file.processingFormat, frameCapacity: 1024)!
        let temp = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: temp, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: temp) }
        let key = SymmetricKey(size: .bits256)
        let store = try Archive.create(in: temp, key: key)
        let decoder = try Recognizer(model, track: .app, offset: 4, language: "pt", terms: "reunião")
        var rec = Recording(created: Date(), source: "Sintético")
        while file.framePosition < file.length {
            try file.read(into: input)
            rec.phrases += try decoder.push(converter.process(input))
        }
        rec.phrases += try decoder.finish()
        try decoder.checkpoint(store, &rec, force: true)
        try store.save(rec)
        let restored = try store.load()
        guard let first = restored.phrases.first, first.start >= 4,
            restored.transcript.lowercased().contains("projeto"),
            !restored.closed, restored.transcript == rec.transcript,
            try store.excerpt(first, in: restored).contains(where: { abs($0) > 0.001 })
        else { throw EscutaError("Falha no reconhecimento ou na reprodução.") }
        print(restored.transcript)
        rec.closed = true
        rec.revision = "Revisão"
        try store.save(rec)
        guard try store.load().revision == rec.revision, try store.load().transcript == restored.transcript
        else { throw EscutaError("Revisão alterou o original.") }
        let signer = Curve25519.Signing.PrivateKey()
        let pack = temp.appendingPathComponent("test.mespack")
        try Data().write(to: pack)
        let out = try FileHandle(forWritingTo: pack)
        let snapshot = try Snapshot(store, output: out)
        try out.close()
        let sealed = try snapshot.signed(request: "Resuma", signer: signer)
        let lines = sealed.split(separator: 10, maxSplits: 1)
        let signature = Data(
            base64Encoded: String(decoding: lines[0], as: UTF8.self).components(separatedBy: " · ")[1])!
        let payload = Data(lines[1])
        guard signer.publicKey.isValidSignature(signature, for: payload),
            !signer.publicKey.isValidSignature(signature, for: payload + Data([1])),
            !Curve25519.Signing.PrivateKey().publicKey.isValidSignature(signature, for: payload),
            String(decoding: payload, as: UTF8.self).contains("Revisão humana"),
            snapshot.digest == Data(SHA256.hash(data: try Data(contentsOf: pack)))
        else { throw EscutaError("Selo inválido.") }
        let dest = temp.appendingPathComponent("dest")
        let source = try FileHandle(forReadingFrom: pack)
        let imported = try Snapshot.restore(source, in: dest, key: key)
        try source.close()
        guard try Snapshot(imported).digest == snapshot.digest else {
            throw EscutaError("Restauração divergente.")
        }
        let segment = imported.url.appendingPathComponent("0.mes")
        var damaged = try Data(contentsOf: segment)
        damaged[0] ^= 1
        try damaged.write(to: segment)
        guard (try? Snapshot(imported)) == nil else { throw EscutaError("Áudio adulterado aceito.") }
        if CommandLine.arguments.count == 4 {
            let dir = URL(fileURLWithPath: CommandLine.arguments[3])
            try sealed.write(to: dir.appendingPathComponent("synthetic.txt"))
            try signer.publicKey.rawRepresentation.base64EncodedData().write(
                to: dir.appendingPathComponent("synthetic.pub"))
            try FileManager.default.copyItem(at: pack, to: dir.appendingPathComponent("synthetic.mespack"))
        }
        print("OK · assinatura, adulteração, chave divergente, cópia e restauração")
        let other = try Archive(url: store.url, key: SymmetricKey(size: .bits256))
        guard (try? other.load()) == nil else { throw EscutaError("Chave inválida aceita.") }
        let index = store.url.appendingPathComponent("index.mes")
        var bytes = try Data(contentsOf: index)
        bytes[0] ^= 1
        try bytes.write(to: index)
        guard (try? store.load()) == nil else { throw EscutaError("Arquivo inválido aceito.") }
        print("OK · voz sintética, timestamps, áudio, revisão e proteção do arquivo")
    }
}
