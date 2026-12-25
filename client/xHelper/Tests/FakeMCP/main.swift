import Foundation
import Darwin

// FakeMCP — 测试用 MCP stdio 服务器（模拟各类正常/畸形/慢/大输出行为）。
// 用法：FakeMCP --mode <mode> [--record <path>] [--init-delay-ms <n>] [--tool-desc-len <n>] [--gate <file>]

struct Options {
    var mode = "normal"
    var recordPath: String?
    var initDelayMs = 0
    var toolDescLen = 0
    var gate: String?
}

func parseOptions() -> Options {
    var opts = Options()
    opts.recordPath = ProcessInfo.processInfo.environment["FAKEMCP_RECORD"]
    var args = Array(CommandLine.arguments.dropFirst())
    while !args.isEmpty {
        let arg = args.removeFirst()
        func next() -> String { args.isEmpty ? "" : args.removeFirst() }
        switch arg {
        case "--mode": opts.mode = next()
        case "--record": opts.recordPath = next()
        case "--init-delay-ms": opts.initDelayMs = Int(next()) ?? 0
        case "--tool-desc-len": opts.toolDescLen = Int(next()) ?? 0
        case "--gate": opts.gate = next()
        default: break
        }
    }
    return opts
}

let options = parseOptions()
if options.mode == "ignore-term" {
    signal(SIGTERM, SIG_IGN)
}
let myPid = Int(getpid())

func nowTS() -> Double { Date().timeIntervalSince1970 }

func record(_ event: String, extra: [String: Any] = [:]) {
    guard let path = options.recordPath, !path.isEmpty else { return }
    var obj: [String: Any] = [
        "event": event,
        "pid": myPid,
        "ts": nowTS(),
    ]
    for (k, v) in extra { obj[k] = v }
    guard let data = try? JSONSerialization.data(withJSONObject: obj, options: [.sortedKeys]) else { return }
    var line = data
    line.append(0x0A)
    let fd = open(path, O_CREAT | O_WRONLY | O_APPEND, 0o600)
    guard fd >= 0 else { return }
    line.withUnsafeBytes { buf in
        _ = write(fd, buf.baseAddress, buf.count)
    }
    close(fd)
}

func writeStdout(_ data: Data) {
    FileHandle.standardOutput.write(data)
}

func writeStderr(_ text: String) {
    FileHandle.standardError.write(Data(text.utf8))
}

func sendJSON(_ obj: [String: Any]) {
    guard let data = try? JSONSerialization.data(withJSONObject: obj) else { return }
    var line = data
    line.append(0x0A)
    writeStdout(line)
}

func sleepMs(_ ms: Int) {
    guard ms > 0 else { return }
    usleep(UInt32(ms) * 1000)
}

// MARK: - 工具清单

func padDesc(_ base: String, to targetLen: Int) -> String {
    guard targetLen > base.count else { return base }
    return base + String(repeating: "x", count: targetLen - base.count)
}

func normalTools() -> [[String: Any]] {
    [
        [
            "name": "echo",
            "description": "Echo text back",
            "inputSchema": [
                "type": "object",
                "properties": ["text": ["type": "string", "description": "text to echo"]],
                "required": ["text"],
            ],
        ],
        [
            "name": "sum",
            "description": "Add two numbers a and b",
            "inputSchema": [
                "type": "object",
                "properties": [
                    "a": ["type": "number", "description": "first number"],
                    "b": ["type": "number", "description": "second number"],
                ],
                "required": ["a", "b"],
            ],
        ],
        [
            "name": "get_time",
            "description": "Get current server time",
            "inputSchema": ["type": "object", "properties": [String: Any]()],
        ],
        [
            "name": "search_notes",
            "description": "搜索知识库笔记（按关键词）",
            "inputSchema": [
                "type": "object",
                "properties": ["query": ["type": "string", "description": "关键词"]],
                "required": ["query"],
            ],
        ],
        [
            "name": "read_note",
            "description": "Read a note by id",
            "inputSchema": [
                "type": "object",
                "properties": ["id": ["type": "string", "description": "note id"]],
                "required": ["id"],
            ],
        ],
    ]
}

func toolsV2() -> [[String: Any]] {
    [
        [
            "name": "ping_v2",
            "description": "Ping the v2 server",
            "inputSchema": ["type": "object", "properties": [String: Any]()],
        ],
        [
            "name": "lookup_v2",
            "description": "Lookup records in v2 index",
            "inputSchema": [
                "type": "object",
                "properties": ["key": ["type": "string", "description": "lookup key"]],
                "required": ["key"],
            ],
        ],
    ]
}

func bigTools() -> [[String: Any]] {
    (0..<120).map { i in
        let base: String
        if i == 10 {
            base = "搜索知识库中的笔记与文档 search notes and documents"
        } else if i == 20 {
            base = "Create a new issue in the repository"
        } else if i == 30 {
            base = "List repositories for the authenticated user"
        } else {
            base = "Big tool number \(i) for bulk testing"
        }
        return [
            "name": String(format: "tool_%03d", i),
            "description": padDesc(base, to: options.toolDescLen),
            "inputSchema": [
                "type": "object",
                "properties": ["value": ["type": "string", "description": "input value"]],
            ],
        ]
    }
}

func bigSchemaTools() -> [[String: Any]] {
    var props: [String: Any] = [:]
    var required: [String] = []
    for i in 0..<80 {
        let name = String(format: "field_%03d", i)
        props[name] = [
            "type": "string",
            "description": "A long description for field \(i) used to push the schema over four kilobytes — padding padding padding padding padding.",
        ]
        if i == 0 { required.append(name) }
    }
    return [
        [
            "name": "big_schema_tool",
            "description": "A tool with a large input schema",
            "inputSchema": [
                "type": "object",
                "properties": props,
                "required": required,
            ],
        ],
        [
            "name": "echo",
            "description": "Echo text back",
            "inputSchema": ["type": "object", "properties": ["text": ["type": "string"]]],
        ],
    ]
}

/// oversize-catalog：构造 tools/list 响应刚好 < 1MB，但缓存紧凑 JSON（多 fetched_at/version 字段）> 1MB。
func oversizeCatalogTools() -> [[String: Any]] {
    var tools: [[String: Any]] = []
    // 20 个工具，每个 schema 约 50KB：空壳先估，再用描述字符填充到目标大小。
    let padPiece = String(repeating: "p", count: 1024)
    for i in 0..<20 {
        var props: [String: Any] = [:]
        for j in 0..<10 {
            props[String(format: "arg_%02d", j)] = [
                "type": "string",
                "description": "argument \(j) of tool \(i)",
            ]
        }
        let descBase = "oversize tool \(i) " + String(repeating: padPiece, count: 48)
        tools.append([
            "name": String(format: "big_%02d", i),
            "description": descBase,
            "inputSchema": [
                "type": "object",
                "properties": props,
            ],
        ])
    }
    return tools
}

func makeTools() -> [[String: Any]] {
    switch options.mode {
    case "tools-v2":
        return toolsV2()
    case "env-probe":
        var tools = normalTools()
        tools.append([
            "name": "getenv",
            "description": "Read one environment variable",
            "inputSchema": [
                "type": "object",
                "properties": ["key": ["type": "string", "description": "env key"]],
                "required": ["key"],
            ],
        ])
        return tools
    case "normal", "hang-handshake", "crash-on-start", "exit-on-call", "big-result", "slow-call",
         "gate-call", "malformed-stdout", "huge-line", "child-spawner", "ignore-term":
        return normalTools()
    case "empty":
        return []
    case "big-tools":
        return bigTools()
    case "big-schema":
        return bigSchemaTools()
    case "oversize-catalog":
        return oversizeCatalogTools()
    default:
        return normalTools()
    }
}

let tools = makeTools()

/// 调整 oversize-catalog 的 tools/list 响应到目标大小（< 1MB 但缓存 > 1MB）。
func tunedOversizeResponse(id: Int64) -> Data {
    var list = tools
    func build(_ extraPadding: Int) -> Data {
        var copy = list
        if extraPadding > 0, !copy.isEmpty {
            var first = copy[0]
            let base = (first["description"] as? String) ?? ""
            first["description"] = base + String(repeating: "q", count: extraPadding)
            copy[0] = first
        }
        let obj: [String: Any] = [
            "jsonrpc": "2.0",
            "id": id,
            "result": ["tools": copy],
        ]
        var data = (try? JSONSerialization.data(withJSONObject: obj)) ?? Data()
        data.append(0x0A)
        return data
    }
    // 目标：响应行长 = cap - 24；缓存比响应大约 60 字节 → 超过 1MB 触发 schemas_omitted。
    let target = 1_048_576 - 24
    var data = build(0)
    if data.count < target {
        let delta = target - data.count
        data = build(delta)
    }
    list = tools
    return data
}

// MARK: - 启动副作用

if options.mode == "crash-on-start" {
    record("spawn", extra: ["mode": options.mode, "args": Array(CommandLine.arguments.dropFirst())])
    exit(7)
}

var spawnedChildPid: Int32?
if options.mode == "child-spawner" {
    let child = Process()
    child.executableURL = URL(fileURLWithPath: "/bin/sleep")
    child.arguments = ["300"]
    child.standardInput = FileHandle.nullDevice
    child.standardOutput = FileHandle.nullDevice
    child.standardError = FileHandle.nullDevice
    if (try? child.run()) != nil {
        spawnedChildPid = child.processIdentifier
        record("child", extra: ["child_pid": Int(child.processIdentifier)])
    }
}

record("spawn", extra: [
    "mode": options.mode,
    "args": Array(CommandLine.arguments.dropFirst()),
    "child_pid": spawnedChildPid.map { Int($0) } ?? NSNull(),
])

if options.mode == "malformed-stdout" {
    // 非 JSON 垃圾行
    for i in 0..<5 {
        writeStdout(Data("garbage-line-\(i)\n".utf8))
    }
    // stderr 30 行（最后一行 700 字节验证 500 字节截断）
    for i in 1...29 {
        writeStderr(String(format: "err-line-%02d\n", i))
    }
    writeStderr(String(repeating: "E", count: 700) + "\n")
}

// MARK: - 请求循环

func handleToolsCall(id: Int64, params: [String: Any]) {
    let name = (params["name"] as? String) ?? ""
    let args = (params["arguments"] as? [String: Any]) ?? [:]
    record("call", extra: ["tool": name, "args": args])

    switch options.mode {
    case "exit-on-call":
        exit(3)
    case "slow-call":
        sleep(3)
    case "gate-call":
        let gatePath = (args["gate"] as? String) ?? options.gate ?? ""
        if !gatePath.isEmpty {
            while !FileManager.default.fileExists(atPath: gatePath) {
                usleep(20_000)
            }
        }
    default:
        break
    }

    let text: String
    if options.mode == "env-probe", name == "getenv", let key = args["key"] as? String {
        text = ProcessInfo.processInfo.environment[key] ?? "<nil>"
    } else if options.mode == "big-result" {
        text = String(repeating: "A", count: 250 * 1024)
    } else if options.mode == "huge-line" {
        text = String(repeating: "H", count: 1_200_000)
    } else if name == "sum",
              let a = args["a"] as? NSNumber, let b = args["b"] as? NSNumber {
        text = "\(a.doubleValue + b.doubleValue)"
    } else if name == "echo", let t = args["text"] as? String {
        text = "echo:\(t)"
    } else {
        let argsData = (try? JSONSerialization.data(withJSONObject: args, options: [.sortedKeys])) ?? Data("{}".utf8)
        text = "ok:\(name):\(String(decoding: argsData, as: UTF8.self))"
    }
    sendJSON([
        "jsonrpc": "2.0",
        "id": id,
        "result": [
            "content": [
                ["type": "text", "text": text],
            ],
        ],
    ])
}

while let line = readLine(strippingNewline: true) {
    guard let data = line.data(using: .utf8),
          let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
        continue
    }
    let method = (obj["method"] as? String) ?? ""
    let id = (obj["id"] as? NSNumber)?.int64Value

    switch method {
    case "initialize":
        if options.mode == "hang-handshake" {
            continue
        }
        sleepMs(options.initDelayMs)
        guard let id else { continue }
        sendJSON([
            "jsonrpc": "2.0",
            "id": id,
            "result": [
                "protocolVersion": "2024-11-05",
                "capabilities": [String: Any](),
                "serverInfo": ["name": "FakeMCP", "version": "1.0.0"],
            ],
        ])
    case "notifications/initialized":
        continue
    case "tools/list":
        if options.mode == "hang-handshake" { continue }
        guard let id else { continue }
        if options.mode == "oversize-catalog" {
            writeStdout(tunedOversizeResponse(id: id))
        } else {
            sendJSON([
                "jsonrpc": "2.0",
                "id": id,
                "result": ["tools": tools],
            ])
        }
    case "tools/call":
        guard let id else { continue }
        let params = (obj["params"] as? [String: Any]) ?? [:]
        handleToolsCall(id: id, params: params)
    default:
        if let id {
            sendJSON([
                "jsonrpc": "2.0",
                "id": id,
                "error": ["code": -32601, "message": "Method not found: \(method)"],
            ])
        }
    }
}
