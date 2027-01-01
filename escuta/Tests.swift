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
