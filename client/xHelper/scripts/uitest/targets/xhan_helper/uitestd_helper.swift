import Darwin
import Foundation

// TCC 固定身份 helper：以 .app 父进程身份拉起 worktree 的 uitestd wrapper，
// 转发退出/信号。权限（辅助功能/屏幕录制/自动化）授给本 .app 一次即可。
var gChildPid: pid_t = 0

func forwardSignal(_ sig: Int32) {
    if gChildPid > 0 {
        kill(gChildPid, sig)
    }
}

func runMain() -> Int32 {
    let args = CommandLine.arguments
    guard args.count >= 2 else {
        fputs("usage: uitestd-helper <wrapper> [args...]\n", stderr)
        return 2
    }
    let wrapper = args[1]
    let childArgs = Array(args.dropFirst(2))
    let process = Process()
    process.executableURL = URL(fileURLWithPath: "/bin/bash")
    process.arguments = [wrapper] + childArgs
    process.environment = ProcessInfo.processInfo.environment
    process.standardInput = FileHandle.standardInput
    process.standardOutput = FileHandle.standardOutput
    process.standardError = FileHandle.standardError
    for sig in [SIGTERM, SIGINT, SIGHUP] {
        signal(sig, forwardSignal)
    }
    do {
        try process.run()
    } catch {
        fputs("uitestd-helper: spawn failed: \(error)\n", stderr)
        return 127
    }
    gChildPid = process.processIdentifier
    process.waitUntilExit()
    return process.terminationStatus
}

exit(runMain())
