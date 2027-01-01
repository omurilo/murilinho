import Foundation

final class Model {
    let handle: OpaquePointer
    init(_ folder: URL) throws {
        var error = [CChar](repeating: 0, count: 512)
        guard
            let m = tinyasr_load_file(
                folder.appendingPathComponent("en-es-it-pt.tzf").path,
                folder.appendingPathComponent("silero_vad.onnx").path, &error, error.count)
        else { throw EscutaError("Não foi possível carregar os modelos do TinyASR.") }
        handle = m
        tinyasr_set_threads(m, 2)
    }
    deinit { tinyasr_free(handle) }
}

private struct Word: Decodable {
    let text: String
    let start: Double
    let end: Double
    let join: Bool?
}

private struct Update: Decodable {
    let type: String
    let words: [Word]?
    let open: [Word]?
    let tail: [Word]?
}

final class Recognizer {
    private let model: Model
    private let session: OpaquePointer
    let track: Track
    let offset: Double
    private(set) var samples = 0
    private(set) var partial = ""
    private var pending = [Float]()
    var end: Double { offset + Double(samples) / 16000 }

    init(_ model: Model, track: Track, offset: Double, language: String, terms: String) throws {
        self.model = model
        self.track = track
        self.offset = offset
        var error = [CChar](repeating: 0, count: 256)
        guard let s = tinyasr_session_new(model.handle, language, nil, 0, 0, &error, error.count)
        else { throw EscutaError("O idioma não está disponível no modelo.") }
        session = s
        if !terms.isEmpty { tinyasr_session_set_context(s, nil, terms, nil, 0) }
    }

    deinit { tinyasr_session_free(session) }

    private func text(_ words: [Word]) -> String {
        words.reduce(into: "") { out, word in
            if !out.isEmpty && word.join != true { out += " " }
            out += word.text
        }
    }

    private func consume(_ ptr: UnsafePointer<CChar>?) throws -> [Phrase] {
        guard let ptr else { return [] }
        let updates = try JSONDecoder().decode([Update].self, from: Data(String(cString: ptr).utf8))
        var result = [Phrase]()
        for update in updates {
            switch update.type {
            case "partial":
                partial = text((update.open ?? []) + (update.tail ?? []))
            case "commit":
                partial = ""
                let words = update.words ?? []
                for i in stride(from: 0, to: words.count, by: 28) {
                    let slice = Array(words[i..<min(i + 28, words.count)])
                    result.append(
                        Phrase(
                            track: track, start: offset + slice[0].start,
                            end: offset + slice[slice.count - 1].end, text: text(slice)))
                }
            default: break
            }
        }
        return result
    }

    func push(_ audio: [Float]) throws -> [Phrase] {
        samples += audio.count
        pending += audio
        return try audio.withUnsafeBufferPointer {
            try consume(tinyasr_session_push(session, $0.baseAddress, $0.count))
        }
    }

    func finish() throws -> [Phrase] { try consume(tinyasr_session_finish(session)) }

    func checkpoint(_ archive: Archive, _ recording: inout Recording, force: Bool) throws {
        guard !pending.isEmpty && (force || pending.count >= 16000 * 15) else { return }
        let part = Chunk(track: track, start: end - Double(pending.count) / 16000, samples: pending.count)
        try archive.store(pending, at: recording.chunks.count)
        recording.chunks.append(part)
        pending.removeAll(keepingCapacity: true)
        try archive.save(recording)
    }
}
