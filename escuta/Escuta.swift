import AVFoundation
import AppKit
import SwiftUI
import UniformTypeIdentifiers

@MainActor final class Desk: ObservableObject {
    enum Phase: String { case idle, starting, recording, pausing, paused, finishing }
    @Published var phase = Phase.idle { didSet { publishStatus() } }
    private func publishStatus() {
        // Only the transient capture state is visible to the local dashboard.
        try? Data(phase.rawValue.utf8).write(to: Self.local.appendingPathComponent("phase"), options: .atomic)
    }
    @Published var selected: Int32 = 0
    @Published var sources = [NSRunningApplication]()
    @Published var folder: URL
    @Published var driveSheet = false
    @Published var working = false
    @Published var sessions = [URL]()
    @Published var archive: Archive?
    @Published var recording: Recording?
    @Published var draft = ""
    @Published var request = ""
    @Published var live = Live(lines: [], partial: [], levels: [:])
    @Published var mic = false
    @Published var consent = false
    @Published var terms = ""
    @Published var language = "pt"
    @Published var message = ""
    @Published var started = Date()
    private var capture: Capture?
    private var failure: Error?
    private var runningApp: NSRunningApplication?
    private var player: AVAudioPlayer?
    private var deadline: Task<Void, Never>?
    private var epoch = UUID()
    static var local: URL {
        FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("Murilinho Escuta", isDirectory: true)
    }
    var busy: Bool { phase != .idle }
    var dirty: Bool { recording.map { draft != ($0.revision ?? $0.transcript) } ?? false }
    var browser: Bool {
        guard let app = sources.first(where: { $0.processIdentifier == selected }) else { return false }
        return !["com.tinyspeck.slackmacgap", "us.zoom.xos", "com.microsoft.teams2", "com.microsoft.teams"]
            .contains(app.bundleIdentifier ?? "")
    }

    init() {
        folder = UserDefaults.standard.url(forKey: "library") ?? Self.local
        try? FileManager.default.createDirectory(
            at: Self.local, withIntermediateDirectories: true,
            attributes: [.posixPermissions: 0o700])
        refresh()
        scan()
    }

    func refresh() {
        guard !busy else { return }
        sources = NSWorkspace.shared.runningApplications.filter {
            $0.activationPolicy == .regular
                && $0.processIdentifier != ProcessInfo.processInfo.processIdentifier
        }.sorted { ($0.localizedName ?? "") < ($1.localizedName ?? "") }
        selected =
            sources.first(where: { $0.bundleIdentifier == "com.tinyspeck.slackmacgap" })?.processIdentifier
            ?? 0
        consent = false
    }

    func scan() {
        do {
            let files = try FileManager.default.contentsOfDirectory(
                at: folder, includingPropertiesForKeys: [.creationDateKey], options: [.skipsHiddenFiles])
            sessions = files.filter {
                UUID(uuidString: $0.lastPathComponent) != nil
                    && FileManager.default.fileExists(atPath: $0.appendingPathComponent("index.mes").path)
            }.sorted { Self.date($0) > Self.date($1) }
        } catch {
            sessions = []
            message = "Pasta indisponível. Confira a conexão do Drive ou escolha outra pasta."
        }
    }

    static func date(_ url: URL) -> Date {
        (try? url.resourceValues(forKeys: [.creationDateKey]).creationDate) ?? .distantPast
    }

    func switchFolder(_ url: URL) {
        guard !busy, !dirty else { return }
        do {
            try FileManager.default.createDirectory(
                at: url, withIntermediateDirectories: true,
                attributes: [.posixPermissions: 0o700])
            clear()
            folder = url
            UserDefaults.standard.set(url, forKey: "library")
            scan()
        } catch { message = error.localizedDescription }
    }

    func choose() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.canCreateDirectories = true
        panel.message =
            "Escolha uma pasta privada em Meu Drive ou no Mac. O Escuta criará uma subpasta criptografada."
        guard panel.runModal() == .OK, let url = panel.url else { return }
        switchFolder(url.appendingPathComponent("Murilinho Escuta", isDirectory: true))
    }

    func clear() {
        player?.stop()
        archive = nil
        recording = nil
        message = ""
        draft = ""
        request = ""
        consent = false
        live = Live(lines: [], partial: [], levels: [:])
    }

    func open(_ url: URL) {
        guard !busy, !dirty else { return }
        do {
            let file = try Archive(url: url, key: Keyring.localKey(create: false))
            let rec = try file.load()
            clear()
            archive = file
            recording = rec
            draft = rec.revision ?? rec.transcript
        } catch { message = "Sessão indisponível. Confira o download no Drive e a chave deste Mac." }
    }

    func save() {
        guard var rec = recording, let file = archive, !busy else { return }
        do {
            rec.revision = draft
            try file.save(rec)
            recording = rec
            message = "Revisão salva. O original foi preservado."
        } catch { message = error.localizedDescription }
    }

    func start() async {
        guard !busy, consent, let app = sources.first(where: { $0.processIdentifier == selected }),
            !app.isTerminated, let source = app.localizedName
        else { return }
        clear()
        phase = .starting
        runningApp = app
        epoch = UUID()
        let current = epoch
        failure = nil
        do {
            if mic {
                let granted = await AVCaptureDevice.requestAccess(for: .audio)
                guard granted else {
                    throw EscutaError("Microfone sem acesso. Autorize no macOS ou desmarque a opção.")
                }
            }
            guard let resources = Bundle.main.resourceURL else {
                throw EscutaError("Recursos indisponíveis.")
            }
            let model = try Model(resources)
            let file = try Archive.create(in: folder, key: Keyring.localKey(create: true))
            archive = file
            let engine = try Capture(
                model: model, archive: file, source: source, language: language, terms: terms,
                live: { [weak self] snapshot in
                    Task { @MainActor in
                        guard let self, current == self.epoch, self.phase == .recording else { return }
                        self.live = snapshot
                    }
                },
                failed: { [weak self] error in
                    Task { @MainActor in
                        guard let self, current == self.epoch else { return }
                        self.failure = error
                        if self.phase == .recording { await self.stop(final: true) }
                    }
                })
            capture = engine
            started = Date()
            try await resumeStream()
            guard phase == .recording else { return }
            deadline = Task { [weak self] in
                while !Task.isCancelled {
                    do { try await Task.sleep(for: .seconds(2)) } catch { return }
                    guard let self, current == self.epoch else { return }
                    self.publishStatus()
                    if self.runningApp?.isTerminated != false
                        || Date().timeIntervalSince(self.started) >= 7200
                    {
                        if self.phase == .paused || self.phase == .recording {
                            await self.stop(final: true)
                            return
                        }
                    }
                }
            }
        } catch {
            phase = .idle
            capture = nil
            message = error.localizedDescription
            scan()
        }
    }

    private func resumeStream() async throws {
        guard let capture, let app = runningApp, !app.isTerminated else {
            throw EscutaError("O aplicativo foi fechado.")
        }
        try await capture.start(pid: app.processIdentifier, mic: mic)
        phase = .recording
        if failure != nil { await stop(final: true) }
    }

    func resume() async {
        guard phase == .paused else { return }
        phase = .starting
        do { try await resumeStream() } catch {
            phase = .paused
            message = error.localizedDescription
        }
    }

    func stop(final: Bool) async {
        guard let engine = capture, phase == .recording || (final && phase == .paused) else { return }
        phase = final ? .finishing : .pausing
        do {
            let rec = try await engine.stop(final: final)
            if !final && failure == nil {
                phase = .paused
                live = Live(lines: Array(rec.phrases.suffix(5)), partial: [], levels: [:])
                return
            }
            recording = rec
            draft = rec.transcript
            if let error = failure { message = "Captura interrompida. " + error.localizedDescription }
        } catch {
            message = "Falha ao finalizar. Confira o último ponto salvo. " + error.localizedDescription
            if engine.hasStream {
                phase = .recording
                return
            }
        }
        epoch = UUID()
        deadline?.cancel()
        capture = nil
        phase = .idle
        scan()
    }

    func play(_ phrase: Phrase) {
        guard let rec = recording, let file = archive else { return }
        do {
            let pcm = try file.excerpt(phrase, in: rec)
            var wav = Data()
            func add<T: FixedWidthInteger>(_ value: T) {
                withUnsafeBytes(of: value.littleEndian) { wav.append(contentsOf: $0) }
            }
            wav.append(Data("RIFF".utf8))
            add(UInt32(36 + pcm.count * 2))
            wav.append(Data("WAVEfmt ".utf8))
            add(UInt32(16))
            add(UInt16(1))
            add(UInt16(1))
            add(UInt32(16000))
            add(UInt32(32000))
            add(UInt16(2))
            add(UInt16(16))
            wav.append(Data("data".utf8))
            add(UInt32(pcm.count * 2))
            for sample in pcm { add(Int16(clamping: Int(sample * 32767))) }
            player = try AVAudioPlayer(data: wav)
            player?.play()
        } catch { message = error.localizedDescription }
    }

    func export(context: Bool, share: Bool = false, publicKey: Bool = false) {
        guard !busy, !dirty, !working, let file = archive else { return }
        let panel = NSSavePanel()
        panel.allowedContentTypes = [.plainText]
        panel.nameFieldStringValue =
            publicKey ? "escuta-publica.txt" : (context ? "pedido.txt" : "transcricao.txt")
        panel.message =
            publicKey
            ? "Envie esta chave pública por um canal confiável, separado do texto."
            : "O TXT assinado é legível. Confira a pasta e os destinatários."
        guard panel.runModal() == .OK, let url = panel.url else { return }
        working = true
        let prompt = context ? request : nil
        Task {
            defer { working = false }
            do {
                let signer = try Keyring.signer()
                let bytes = try await Task.detached {
                    if publicKey {
                        return Data(signer.publicKey.rawRepresentation.base64EncodedString().utf8)
                    }
                    return try Snapshot(file).signed(request: prompt, signer: signer)
                }.value
                try bytes.write(to: url, options: .atomic)
                if share, let view = NSApp.keyWindow?.contentView {
                    NSSharingServicePicker(items: [url]).show(
                        relativeTo: view.bounds, of: view, preferredEdge: .minY)
                } else {
                    NSWorkspace.shared.activateFileViewerSelecting([url])
                }
                message =
                    context ? "Anexe o TXT assinado ao pedido na DM. Nada foi enviado." : "Arquivo exportado."
            } catch { message = "Exportação cancelada. Confira a chave e a integridade da sessão." }
        }
    }
}

struct DriveView: View {
    @ObservedObject var desk: Desk
    let drive = Drive(root: Desk.local)
    @State private var copies = [String]()
    @State private var feedback = ""
    @State private var connected = Drive(root: Desk.local).connected
    @State private var confirm = false
    func run(_ action: @escaping () async throws -> String) {
        desk.working = true
        feedback = "Aguarde…"
        Task { @MainActor in
            defer { desk.working = false }
            do { feedback = try await action() } catch { feedback = error.localizedDescription }
            connected = drive.connected
        }
    }
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Google Drive").font(.title.bold())
            Text(
                "Escolha a conta no navegador. O rclone acessa os arquivos criados por ele. A autorização fica no perfil local. A cópia cifrada vai para Meu Drive e o original fica no Mac."
            )
            HStack {
                Button(connected ? "Trocar conta…" : "Conectar Google Drive…") {
                    copies = []
                    run {
                        try await Task.detached { try drive.connect() }.value
                        return "Conta conectada."
                    }
                }
                if connected {
                    Button("Listar cópias") {
                        run {
                            copies = try await Task.detached { try drive.list() }.value
                            return "\(copies.count) cópias disponíveis."
                        }
                    }
                }
            }
            if connected, let file = desk.archive {
                Button("Guardar sessão aberta no Drive…") { confirm = true }
                    .confirmationDialog(
                        "Enviar uma cópia cifrada para a conta conectada?", isPresented: $confirm
                    ) {
                        Button("Enviar cópia") {
                            run {
                                try await Task.detached { try drive.upload(file) }.value
                                return "Cópia enviada ao Drive."
                            }
                        }
                    }
            }
            List(copies, id: \.self) { name in
                HStack {
                    Text(
                        Date(timeIntervalSince1970: Double(name.split(separator: "-")[1]) ?? 0), style: .date)
                    Text(
                        Date(timeIntervalSince1970: Double(name.split(separator: "-")[1]) ?? 0), style: .time)
                    Spacer()
                    Button("Restaurar na biblioteca") {
                        let folder = desk.folder
                        run {
                            let restored = try await Task.detached {
                                try drive.restore(name, in: folder, key: Keyring.localKey(create: false))
                            }.value
                            desk.scan()
                            desk.open(restored.url)
                            return "Sessão restaurada."
                        }
                    }
                }
            }
            Text(feedback).foregroundStyle(.secondary)
            Button("Fechar") { desk.driveSheet = false }
        }.padding(24).frame(width: 520, height: 460).disabled(desk.working).interactiveDismissDisabled(
            desk.working)
    }
}

struct LibraryView: View {
    @ObservedObject var desk: Desk
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Label("Murilinho Escuta", systemImage: "waveform").font(.headline)
            Button {
                desk.clear()
                desk.refresh()
            } label: {
                Label("Nova escuta", systemImage: "plus").frame(maxWidth: .infinity)
            }.controlSize(.large).buttonStyle(.borderedProminent)
            HStack {
                Text("SESSÕES").font(.caption.bold()).foregroundStyle(.secondary)
                Spacer()
                Button {
                    desk.scan()
                } label: {
                    Image(systemName: "arrow.clockwise")
                }.buttonStyle(.plain)
            }
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 5) {
                    if desk.sessions.isEmpty {
                        Text("As escutas salvas vão aparecer aqui.").foregroundStyle(.secondary).font(
                            .callout)
                    }
                    ForEach(desk.sessions, id: \.self) { url in
                        Button {
                            desk.open(url)
                        } label: {
                            HStack {
                                Image(systemName: "lock.fill").foregroundStyle(.secondary)
                                Text(Desk.date(url), format: .dateTime.day().month().hour().minute())
                                Spacer()
                            }.padding(9).background(
                                desk.archive?.url == url ? Color.accentColor.opacity(0.18) : .clear,
                                in: RoundedRectangle(cornerRadius: 8))
                        }.buttonStyle(.plain)
                    }
                }
            }
            Divider()
            Label("Armazenamento", systemImage: "externaldrive").font(.subheadline.bold())
            Text(
                desk.folder == Desk.local
                    ? "Neste Mac" : desk.folder.deletingLastPathComponent().lastPathComponent
            )
            .lineLimit(2).help(desk.folder.path)
            Button("Google Drive direto…") { desk.driveSheet = true }
            Button("Pasta sincronizada…") { desk.choose() }
            if desk.folder != Desk.local { Button("Voltar ao Mac") { desk.switchFolder(Desk.local) } }
            Text("A chave fica neste Mac. Mudar a pasta não move sessões anteriores.").font(.caption)
                .foregroundStyle(.secondary)
        }.padding(18).disabled(desk.busy || desk.dirty || desk.working)
    }
}

struct StartView: View {
    @ObservedObject var desk: Desk
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                Label("TRANSCRIÇÃO LOCAL", systemImage: "lock.shield").font(.caption.bold()).foregroundStyle(
                    .teal)
                Text("Nova escuta").font(.largeTitle.bold())
                Text("Escolha o aplicativo usado na reunião. O reconhecimento de voz roda neste Mac.")
                    .foregroundStyle(.secondary)
                HStack {
                    Picker("Aplicativo", selection: $desk.selected) {
                        Text("Escolher…").tag(Int32(0))
                        ForEach(desk.sources, id: \.processIdentifier) { app in
                            Text(app.localizedName ?? "Aplicativo").tag(app.processIdentifier)
                        }
                    }
                    Button {
                        desk.refresh()
                    } label: {
                        Image(systemName: "arrow.clockwise")
                    }
                }
                if desk.browser && desk.selected != 0 {
                    Label(
                        "No Meet, use um navegador exclusivo para a chamada. O áudio de todas as abas pode entrar.",
                        systemImage: "exclamationmark.triangle"
                    )
                    .foregroundStyle(.orange)
                }
                Picker("Idioma", selection: $desk.language) {
                    Text("Português").tag("pt")
                    Text("Inglês").tag("en")
                    Text("Espanhol").tag("es")
                    Text("Italiano").tag("it")
                }
                TextField("Nomes e termos técnicos, separados por vírgula (opcional)", text: $desk.terms)
                    .textFieldStyle(.roundedBorder)
                Toggle("Incluir meu microfone", isOn: $desk.mic)
                if desk.mic {
                    Text("Silenciar o microfone no app da reunião não silencia o Escuta.").foregroundStyle(
                        .orange)
                }
                Divider()
                Text(
                    "O app inteiro pode ser ouvido, inclusive alertas. Encerre ao sair da chamada. A sessão para após 2 horas ou ao fechar o aplicativo de origem."
                )
                Toggle(
                    "Avisei os participantes e tenho autorização para gravar e transcrever.",
                    isOn: $desk.consent)
                Button {
                    Task { await desk.start() }
                } label: {
                    Label("Iniciar escuta", systemImage: "record.circle").frame(maxWidth: .infinity)
                }.disabled(!desk.consent || desk.selected == 0).controlSize(.large).buttonStyle(
                    .borderedProminent)
            }.frame(maxWidth: 560, alignment: .leading).padding(30)
        }
        .onChange(of: desk.selected) { desk.consent = false }
        .onChange(of: desk.mic) { desk.consent = false }
    }
}

struct Controls: View {
    @ObservedObject var desk: Desk
    var body: some View {
        if desk.phase == .paused {
            Button("Retomar") { Task { await desk.resume() } }
        } else if desk.phase == .recording {
            Button("Pausar") { Task { await desk.stop(final: false) } }
        }
        Button("Encerrar e revisar") { Task { await desk.stop(final: true) } }
            .disabled(desk.phase != .paused && desk.phase != .recording)
    }
}

struct LiveView: View {
    @ObservedObject var desk: Desk
    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            HStack {
                Circle().fill(desk.phase == .paused ? .orange : .red).frame(width: 12, height: 12)
                Text(label).font(.title.bold())
                Spacer()
                if desk.phase != .starting { Text(desk.started, style: .timer).monospacedDigit() }
            }
            if desk.phase == .recording {
                ForEach(desk.mic ? Track.allCases : [.app], id: \.self) { track in
                    HStack {
                        Text(track.rawValue).frame(width: 95, alignment: .leading)
                        ProgressView(value: Double(min(1, (desk.live.levels[track] ?? 0) * 3))).tint(.teal)
                    }
                }
            }
            Divider()
            if desk.live.lines.isEmpty && desk.live.partial.isEmpty {
                Text("Aguardando fala. Confira o nível do áudio antes de continuar.").foregroundStyle(
                    .secondary)
            }
            ForEach(desk.live.lines) { line in Text(line.line).lineLimit(3) }
            ForEach(desk.live.partial, id: \.self) { part in
                Text(part).italic().foregroundStyle(.secondary).lineLimit(3)
            }
            Spacer()
            HStack { Controls(desk: desk) }.controlSize(.large)
        }.padding(30)
    }
    var label: String {
        switch desk.phase {
        case .idle: return ""
        case .starting: return "Preparando captura"
        case .recording: return "Gravando"
        case .pausing: return "Pausando"
        case .paused: return "Pausada"
        case .finishing: return "Salvando sessão"
        }
    }
}

struct ReviewView: View {
    @ObservedObject var desk: Desk
    let recording: Recording
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(recording.source).font(.title.bold())
            Text(recording.created.formatted() + " · \(recording.phrases.count) trechos").foregroundStyle(
                .secondary)
            if !recording.closed {
                Text("Sessão interrompida. O último trecho pode estar incompleto.").foregroundStyle(.orange)
            }
            TabView {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 14) {
                        ForEach(recording.phrases.sorted { $0.start < $1.start }) { line in
                            HStack(alignment: .top) {
                                Button {
                                    desk.play(line)
                                } label: {
                                    Image(systemName: "play.fill")
                                }.help("Ouvir trecho")
                                VStack(alignment: .leading) {
                                    Text(stamp(line.start) + " · " + line.track.rawValue).font(
                                        .caption.bold()
                                    ).foregroundStyle(.secondary)
                                    Text(line.text).textSelection(.enabled)
                                }
                                Spacer()
                            }
                        }
                        if recording.phrases.isEmpty {
                            Text("Nenhuma fala reconhecida. Confira a fonte e o idioma.")
                        }
                    }.padding()
                }.tabItem { Text("Original e áudio") }
                VStack {
                    TextEditor(text: $desk.draft).font(.body)
                    HStack {
                        Button("Desfazer mudanças") {
                            desk.draft = recording.revision ?? recording.transcript
                        }
                        Spacer()
                        Button("Salvar revisão") { desk.save() }.buttonStyle(.borderedProminent)
                    }.disabled(!desk.dirty)
                }.padding().tabItem { Text("Revisar texto") }
            }
            Text("Salve as alterações antes de exportar. O TXT inclui o selo e identifica revisões.").font(
                .caption
            ).foregroundStyle(.secondary)
            HStack {
                Button("Exportar TXT assinado…") { desk.export(context: false) }
                Button("Compartilhar…") { desk.export(context: false, share: true) }
                Button("Chave pública…") { desk.export(context: false, publicKey: true) }
            }.disabled(desk.draft.isEmpty || desk.dirty)
            Divider()
            TextField("O que o Murilinho deve fazer com a transcrição?", text: $desk.request).textFieldStyle(
                .roundedBorder)
            Button("Preparar pedido com contexto…") { desk.export(context: true) }
                .disabled(
                    desk.dirty || desk.request.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                        || desk.draft.isEmpty
                )
        }.padding(22)
    }
}

@main struct Escuta: App {
    @StateObject private var desk = Desk()
    @Environment(\.openWindow) private var openWindow
    var body: some Scene {
        Window("Murilinho Escuta", id: "escuta") {
            HStack(spacing: 0) {
                LibraryView(desk: desk).frame(width: 230).background(.thinMaterial)
                Divider()
                VStack(spacing: 0) {
                    if !desk.message.isEmpty {
                        Text(desk.message).padding(10).frame(maxWidth: .infinity).background(
                            .orange.opacity(0.13))
                    }
                    if desk.busy {
                        LiveView(desk: desk)
                    } else if let rec = desk.recording {
                        ReviewView(desk: desk, recording: rec)
                    } else {
                        StartView(desk: desk)
                    }
                }.frame(maxWidth: .infinity, maxHeight: .infinity)
            }.frame(minWidth: 850, minHeight: 640)
                .disabled(desk.working)
                .sheet(isPresented: $desk.driveSheet) { DriveView(desk: desk) }
                .onOpenURL { url in
                    guard
                        ["murilinho-escuta://open", "murilinho-escuta://drive"].contains(url.absoluteString)
                    else { return }
                    if url.host == "drive", !desk.busy, !desk.dirty, !desk.working { desk.driveSheet = true }
                    openWindow(id: "escuta")
                    NSApp.activate(ignoringOtherApps: true)
                }
        }.defaultSize(width: 950, height: 710)
            .commands {
                CommandGroup(replacing: .appTermination) {
                    Button("Sair do Murilinho Escuta") { NSApp.terminate(nil) }
                        .keyboardShortcut("q").disabled(desk.busy || desk.dirty || desk.working)
                }
            }
        MenuBarExtra {
            Button("Mostrar Murilinho Escuta") {
                openWindow(id: "escuta")
                NSApp.activate(ignoringOtherApps: true)
            }
            if desk.busy { Controls(desk: desk) }
            Divider()
            Button("Sair") { NSApp.terminate(nil) }.disabled(desk.busy || desk.dirty || desk.working)
        } label: {
            if desk.busy {
                Text(desk.phase == .paused ? "Ⅱ Pausada" : "● Escuta")
            } else {
                Image(systemName: "waveform")
            }
        }
    }
}
