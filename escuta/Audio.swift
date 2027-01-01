import AVFoundation
import Foundation
import ScreenCaptureKit

// ScreenCaptureKit may deliver microphone and application audio at different
// rates. Keep converter state per track, including fractional resampling.
final class Mono {
    static let format = AVAudioFormat(standardFormatWithSampleRate: 16000, channels: 1)!
    private var converter: AVAudioConverter?

    func process(_ input: AVAudioPCMBuffer) throws -> [Float] {
        if converter?.inputFormat != input.format {
            converter = AVAudioConverter(from: input.format, to: Self.format)
            converter?.primeMethod = .none
        }
        let count = Double(input.frameLength) * 16000 / input.format.sampleRate
        guard let converter,
            let output = AVAudioPCMBuffer(pcmFormat: Self.format, frameCapacity: UInt32(ceil(count)) + 64)
        else { throw EscutaError("Formato de áudio incompatível.") }
        var sent = false
        var error: NSError?
        let state = converter.convert(to: output, error: &error) { _, status in
            status.pointee = sent ? .noDataNow : .haveData
            if sent { return nil }
            sent = true
            return input
        }
        guard state != .error, let pcm = output.floatChannelData else {
            throw EscutaError("Não foi possível converter o áudio.")
        }
        return Array(UnsafeBufferPointer(start: pcm[0], count: Int(output.frameLength)))
    }
}

struct Live {
    let lines: [Phrase]
    let partial: [String]
    let levels: [Track: Float]
}

// All recognition, checkpoint and finalization work runs on a single FIFO.
// Capture only audio outputs. A pause stops the stream and closes both decoders.
final class Capture: NSObject, SCStreamOutput, SCStreamDelegate, @unchecked Sendable {
    let queue = DispatchQueue(label: "dev.murilinho.escuta.audio", qos: .userInitiated)
    private let model: Model
    private let archive: Archive
    private let language: String
    private let terms: String
    private let live: (Live) -> Void
    private let failed: (Error) -> Void
    private var recording: Recording
    private var tracks = [Track: Recognizer]()
    private var converters = [Track: Mono]()
    private var levels = [Track: Float]()
    private var base: Double?
    private var elapsed: Double = 0
    private var lastUI: Double = 0
    private var interrupted = false
    private var stream: SCStream?
    var hasStream: Bool { stream != nil }

    init(
        model: Model, archive: Archive, source: String, language: String, terms: String,
        live: @escaping (Live) -> Void, failed: @escaping (Error) -> Void
    ) throws {
        self.model = model
        self.archive = archive
        self.language = language
        self.terms = terms
        self.live = live
        self.failed = failed
        recording = Recording(created: Date(), source: source)
        try archive.save(recording)
    }

    func start(pid: pid_t, mic: Bool) async throws {
        let content = try await SCShareableContent.excludingDesktopWindows(true, onScreenWindowsOnly: false)
        guard let app = content.applications.first(where: { $0.processID == pid }),
            let display = content.displays.first
        else { throw EscutaError("Abra o aplicativo da reunião e tente de novo.") }
        let filter = SCContentFilter(display: display, including: [app], exceptingWindows: [])
        let config = SCStreamConfiguration()
        config.capturesAudio = true
        config.captureMicrophone = mic
        config.excludesCurrentProcessAudio = true
        config.sampleRate = 16000
        config.channelCount = 1
        config.width = 2
        config.height = 2
        config.minimumFrameInterval = CMTime(value: 1, timescale: 1)
        let source = SCStream(filter: filter, configuration: config, delegate: self)
        try source.addStreamOutput(self, type: .audio, sampleHandlerQueue: queue)
        if mic { try source.addStreamOutput(self, type: .microphone, sampleHandlerQueue: queue) }
        stream = source
        do { try await source.startCapture() } catch {
            stream = nil
            throw error
        }
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        queue.async {
            self.interrupted = true
            self.failed(error)
        }
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sample: CMSampleBuffer, of type: SCStreamOutputType)
    {
        guard !interrupted, sample.isValid, sample.numSamples > 0, type == .audio || type == .microphone
        else { return }
        let track: Track = type == .microphone ? .mic : .app
        do {
            guard let desc = sample.formatDescription else { throw EscutaError("Áudio sem formato.") }
            let format = AVAudioFormat(cmAudioFormatDescription: desc)
            guard let buffer = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: UInt32(sample.numSamples))
            else { throw EscutaError("Formato de captura inválido.") }
            buffer.frameLength = buffer.frameCapacity
            guard
                CMSampleBufferCopyPCMDataIntoAudioBufferList(
                    sample, at: 0, frameCount: Int32(sample.numSamples),
                    into: buffer.mutableAudioBufferList) == noErr
            else { throw EscutaError("Falha ao ler áudio.") }
            let converter = converters[track] ?? Mono()
            converters[track] = converter
            let audio = try converter.process(buffer)
            guard !audio.isEmpty else { return }
            let pts = sample.presentationTimeStamp.seconds
            guard pts.isFinite else { throw EscutaError("Áudio sem marcação de tempo.") }
            if base == nil { base = pts }
            let offset = elapsed + max(0, pts - (base ?? pts))
            if let previous = tracks[track], offset - previous.end > 0.4 {
                try flush(previous)
                tracks[track] = nil
            }
            if tracks[track] == nil {
                tracks[track] = try Recognizer(
                    model, track: track, offset: offset, language: language, terms: terms)
            }
            guard let decoder = tracks[track] else { return }
            recording.phrases += try decoder.push(audio)
            try decoder.checkpoint(archive, &recording, force: false)
            let peak = audio.reduce(Float.zero) { max($0, abs($1)) }
            levels[track] = max(peak, (levels[track] ?? 0) * 0.94)
            let now = ProcessInfo.processInfo.systemUptime
            if now - lastUI > 0.25 {
                lastUI = now
                live(
                    Live(
                        lines: Array(recording.phrases.suffix(5)),
                        partial: Track.allCases.compactMap { t in
                            guard let s = tracks[t]?.partial, !s.isEmpty else { return nil }
                            return t.rawValue + " · " + s
                        }, levels: levels))
            }
        } catch {
            interrupted = true
            failed(error)
        }
    }

    private func flush(_ decoder: Recognizer) throws {
        recording.phrases += try decoder.finish()
        try decoder.checkpoint(archive, &recording, force: true)
    }

    func stop(final: Bool) async throws -> Recording {
        if let current = stream {
            do { try await current.stopCapture() } catch {
                if !queue.sync(execute: { interrupted }) { throw error }
            }
            stream = nil
        }
        return try await withCheckedThrowingContinuation { done in
            queue.async {
                do {
                    for decoder in self.tracks.values {
                        try self.flush(decoder)
                        self.elapsed = max(self.elapsed, decoder.end)
                    }
                    self.tracks.removeAll()
                    self.converters.removeAll()
                    self.levels.removeAll()
                    self.base = nil
                    self.recording.closed = final && !self.interrupted
                    try self.archive.save(self.recording)
                    done.resume(returning: self.recording)
                } catch { done.resume(throwing: error) }
            }
        }
    }
}
