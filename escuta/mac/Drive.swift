import CryptoKit
import Foundation

// Dedicated Google Drive remote. Never inherit remote overrides or expose rclone output to logs.
struct Drive {
    let root: URL
    var config: URL { root.appendingPathComponent("drive.conf") }
    var connected: Bool { FileManager.default.fileExists(atPath: config.path) }
    private let remote = "escuta:"
    private let pattern = "^Escuta-[0-9]{10}-[A-F0-9-]{36}\\.mespack$"

    @discardableResult
    private func run(_ args: [String], using path: URL? = nil, listing: Bool = false) throws -> String {
        guard
            let binary = ["/opt/homebrew/bin/rclone", "/usr/local/bin/rclone"].first(where: {
                FileManager.default.isExecutableFile(atPath: $0)
            })
        else {
            throw EscutaError("Instale o rclone para conectar o Drive diretamente.")
        }
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: binary)
        proc.environment = [
            "HOME": FileManager.default.homeDirectoryForCurrentUser.path, "PATH": "/usr/bin:/bin",
        ]
        proc.arguments =
            ["--config", (path ?? config).path, "--ask-password=false", "--retries", "1", "--timeout", "2m"]
            + args
        proc.standardError = FileHandle.nullDevice
        proc.standardInput = FileHandle.nullDevice
        let pipe = Pipe()
        proc.standardOutput = listing ? pipe as Any : FileHandle.nullDevice as Any
        try proc.run()
        let data = listing ? pipe.fileHandleForReading.readDataToEndOfFile() : Data()
        proc.waitUntilExit()
        guard proc.terminationStatus == 0 else {
            throw EscutaError(
                "Falha no Drive. Confira a conexão, o acesso da conta e a lista de cópias antes de tentar de novo."
            )
        }
        return String(decoding: data, as: UTF8.self)
    }

    func connect() throws {
        let tmp = root.appendingPathComponent(UUID().uuidString + ".conf")
        defer { try? FileManager.default.removeItem(at: tmp) }
        try run(
            ["config", "create", "escuta", "drive", "scope", "drive.file", "config_is_local", "true"],
            using: tmp)
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: tmp.path)
        try run(
            ["lsf", remote, "--max-depth", "1", "--files-only", "--include", "Escuta-*.mespack"], using: tmp)
        if connected {
            _ = try FileManager.default.replaceItemAt(config, withItemAt: tmp)
        } else {
            try FileManager.default.moveItem(at: tmp, to: config)
        }
    }

    func list() throws -> [String] {
        try run(
            ["lsf", remote, "--max-depth", "1", "--files-only", "--include", "Escuta-*.mespack"],
            listing: true
        )
        .split(separator: "\n").map(String.init).filter {
            $0.range(of: pattern, options: .regularExpression) != nil
        }.sorted(by: >)
    }

    func upload(_ archive: Archive) throws {
        let name = "Escuta-\(Int(Date().timeIntervalSince1970))-\(UUID().uuidString).mespack"
        let file = FileManager.default.temporaryDirectory.appendingPathComponent(name)
        guard
            FileManager.default.createFile(
                atPath: file.path, contents: nil, attributes: [.posixPermissions: 0o600])
        else { throw EscutaError("Sem espaço temporário para a cópia.") }
        defer { try? FileManager.default.removeItem(at: file) }
        let handle = try FileHandle(forWritingTo: file)
        defer { try? handle.close() }
        _ = try Snapshot(archive, output: handle)
        try handle.close()
        try run(["copyto", file.path, remote + name, "--immutable", "--checksum"])
    }

    func restore(_ name: String, in folder: URL, key: SymmetricKey) throws -> Archive {
        guard name.range(of: pattern, options: .regularExpression) != nil else {
            throw EscutaError("Nome inválido.")
        }
        let file = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: file) }
        try run(["copyto", remote + name, file.path, "--max-transfer", "2G", "--cutoff-mode", "hard"])
        let handle = try FileHandle(forReadingFrom: file)
        defer { try? handle.close() }
        return try Snapshot.restore(handle, in: folder, key: key)
    }
}
