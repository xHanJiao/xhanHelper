import AVFoundation
import Foundation
#if os(macOS)
import CoreAudio
#endif

/// 采集与播放共用一个 AVAudioEngine（C3）。
///
/// VPIO 只有在「播放也走同一个 engine」时才有回声参考信号，所以 TTS 从 `AVAudioPlayer`
/// 搬到了挂在这个 engine 上的 `AVAudioPlayerNode`。初始化顺序是硬要求：
/// 接播放图 → 开 VPIO（input + output）→ 装采集 tap → start；顺序反了 AEC 会静默失效。
///
/// 麦克风门：播放期间不把真实音频发给 ASR（否则会把自己念的再识别一遍），只保留最近 600ms
/// 到 pre-roll；但上行流不能空闲——豆包 8 秒收不到音频包会断会话（45000081），所以门控期间
/// 按原节拍补等长静音保活。检测到用户打断时把 pre-roll 冲回去，开头不会丢。
final class VoiceAudioEngine: @unchecked Sendable {
    /// 进程级单例：一个 `AVAudioEngine`、一份 VPIO。设备级资源只能有一个真源，
    /// 多份实例会互相踩（一份空闲关 VPIO 会把另一份正在采集的引擎一起停掉，见 docs/bugs/063）。
    static let shared = VoiceAudioEngine()

    /// 诊断日志出口：app 在 `VoiceChatService.init` 里装 LogBuffer；独立编译的诊断脚本
    /// （`scripts/voice-capture-probe.swift`）可以换成立即 print。引擎本身不依赖 LogBuffer，
    /// 否则那个脚本没法单独编。
    nonisolated(unsafe) static var logSink: (@Sendable (String) -> Void)?

    private init() {
        // 切耳机 / 系统唤醒会让引擎自停：采集中就地重建，别让这一轮后面全丢（docs/bugs/063 的已知未修）
        _ = NotificationCenter.default.addObserver(
            forName: .AVAudioEngineConfigurationChange, object: engine, queue: .main
        ) { [weak self] _ in
            guard let self else { return }
            self.log("engine config changed: running=\(self.engine.isRunning) capturing=\(self.capturing)")
            if self.capturing {
                // 开录初期 ensureGraph 开 VPIO 自己也会发配置变更：本段还没出过帧就先不管，
                // 交给 1 秒监控兜底（否则刚按下的开头会被多停/启一次，见 docs/bugs/057）
                let producedFrames = self.withStats { $0.buffers } > 0
                if producedFrames, Date().timeIntervalSince(self.lastRebuildAt) > 2 {
                    self.rebuildCapture()
                }
            } else if !self.engine.isRunning {
                // 空闲时设备换了：缓存的 VPIO 标记不可信，下次开图重开
                self.inputVPIO = false
                self.outputVPIO = false
            }
        }
    }

    private let engine = AVAudioEngine()
    private let player = AVAudioPlayerNode()
    private let lock = NSLock()

    /// 谁在采 / 谁在播 / 谁 pin 着语音条。设备级资源的唯一真源。
    /// shortcut: 租约不随 owner 销毁自动回收 —— 服务被释放前必须先 `cancel()`（现有 UI 路径都会走）；
    /// 否则 `captureOwner` / `voiceBarOwners` 会永久留在引擎里（之后采集恒 busy、VPIO 不释放）。
    /// 真出现「关 tab 后麦克风一直被占」再补 `releaseAll(owner:)` + `deinit`。
    private var lease = VoiceAudioLease()
    /// 播放完成回调（`interrupted=true` 表示被另一路 TTS 抢占，不是正常播完）
    private var playCompletion: (@Sendable (Bool) -> Void)?
    /// 采集回调随 owner 绑定（原来各 service 在 init 里装，多份会互相覆盖）
    private var onChunk: (@Sendable (Data) -> Void)?
    private var onLevel: (@Sendable (Float) -> Void)?
    private var onError: (@Sendable (String) -> Void)?
    /// 采集被判死（没出帧）：先给界面变红；上层据此提示/收口，不当作致命错误直接终止
    private var onStalled: (@Sendable (String) -> Void)?

    /// tap 是否装着：重建时先摘后装，避免 removeTap 打在没 tap 的 bus 上
    private var tapInstalled = false
    /// 采集健康监控：1 秒一跳看 tap 有没有新 buffer（静音也有帧）
    private var stallTimer: Timer?
    private var stallTicks = 0
    private var lastBuffersSeen = 0
    /// 本次「停顿」是否已经用过一次重建：掉线抖动的设备会挤进一帧再死，
    /// 只看「有帧」就复位会变成无限重建；要连续健康 5 秒才重新给一次机会。
    private var rebuiltThisStall = false
    private var framesHealthySince: Date?
    private var rebuilding = false
    /// 上次重建时刻：抑制重建本身触发的 config change 回环
    private var lastRebuildAt = Date.distantPast

    private var pending = Data()
    private var preroll = Data()
    private let prerollLimit = 19_200 // 600ms @ 16k/16bit/mono
    private var converter: AVAudioConverter?
    private var outFormat: AVAudioFormat?
    /// 采集源（可能是 VPIO 的多声道）先混成单声道的中间格式
    private var monoFormat: AVAudioFormat?
    private var graphReady = false
    /// 两端 VPIO 是否开着（分开记：一端释放失败时另一端不能跟着「以为还开着」）。
    /// VPIO 是**设备级**的：开着的时候系统输出走 AEC 通道，整机音量被压到约 1/6
    /// （要退出 app 才恢复），所以空闲后必须关掉，见 docs/bugs/057。
    private var inputVPIO = false
    private var outputVPIO = false
    private var releaseTask: Task<Void, Never>?
    private var releaseAttempts = 0
    /// 门控的持有者（谁要求「播报期间压住麦克风」）。只对**当前采集 owner** 生效，
    /// 见 `isGatedLocked`：别人遗留的门不会把新采集闷哑。
    private var gateOwners: Set<ObjectIdentifier> = []
    /// 播放代次：`player.stop()` 会触发上一个 buffer 的完成回调，靠它把迟到的回调丢掉，
    /// 否则旧回调会把新一轮的状态清掉并把 engine 停掉。
    private var playGeneration = 0
    private let playbackFormat = AVAudioFormat(standardFormatWithSampleRate: 24_000, channels: 1)!

    /// 「正在采」的唯一判据（原来是实例字段，多份实例会各说各话）
    private var capturing: Bool { withLease { $0.captureOwner != nil } }
    /// 「正在播」同上。不能用 `player.isPlaying` 判断：buffer 播完后它仍是 true，
    /// engine 会永远不停，麦克风占用也就一直不退（菜单栏一直显示麦克风模式）。
    private var playbackActive: Bool { withLease { $0.playbackOwner != nil } }

    // 诊断计数：音频线程写、主线程清零与读，统一走 statsLock（只用于日志）
    private struct CaptureStats {
        var buffers = 0
        var framesOut = 0
        var chunks = 0
        var emptyOut = 0
        var lastLog = Date.distantPast
    }
    private let statsLock = NSLock()
    private var stats = CaptureStats()

    private func withStats<T>(_ body: (inout CaptureStats) -> T) -> T {
        statsLock.lock()
        defer { statsLock.unlock() }
        return body(&stats)
    }

    /// 租约只在锁内读写：音频线程也会读 `captureOwner`（算门控），不能裸改
    private func withLease<T>(_ body: (inout VoiceAudioLease) -> T) -> T {
        lock.lock()
        defer { lock.unlock() }
        return body(&lease)
    }

    /// 开采集。同一时刻只允许一个 owner：别人在采 → 抛 `busy`（后到者被拒，见 docs/bugs/063）。
    /// 回调随这一次绑定，`stopCapture` 时清空。
    func startCapture(owner: ObjectIdentifier,
                      onChunk: @escaping @Sendable (Data) -> Void,
                      onLevel: @escaping @Sendable (Float) -> Void,
                      onError: @escaping @Sendable (String) -> Void,
                      onStalled: @escaping @Sendable (String) -> Void) throws {
        switch withLease({ $0.beginCapture(owner) }) {
        case .alreadyMine:
            log("capture start ignored: already capturing")
            return
        case .busy:
            throw VoiceAudioEngineError.busy
        case .started:
            break
        }
        lock.lock()
        self.onChunk = onChunk
        self.onLevel = onLevel
        self.onError = onError
        self.onStalled = onStalled
        lock.unlock()
        do {
            try beginCaptureIO()
        } catch {
            _ = withLease { $0.endCapture(owner) }
            clearCaptureCallbacks()
            throw error
        }
    }

    private func beginCaptureIO() throws {
        try ensureGraph()
        let input = engine.inputNode
        let inputFormat = input.inputFormat(forBus: 0)
        log("capture start: in=\(fmt(inputFormat)) tapFormat=\(fmt(input.outputFormat(forBus: 0))) " +
            "vpio=\(input.isVoiceProcessingEnabled) engineRunning=\(engine.isRunning)")
        guard inputFormat.sampleRate > 0, inputFormat.channelCount > 0 else {
            throw VoiceAudioEngineError.inputUnavailable(device: Self.defaultInputDeviceName() ?? "未知设备")
        }
        try prepareConverter(inputFormat)
        lock.lock()
        pending = Data()
        preroll = Data()
        lock.unlock()
        withStats { $0 = CaptureStats() }
        installTap(format: inputFormat)
        do {
            try startEngineIfNeeded()
        } catch {
            removeTapIfInstalled()
            log("capture start failed: \(error.localizedDescription)")
            throw error
        }
        log("capture started: engineRunning=\(engine.isRunning) tapFormat=\(fmt(input.inputFormat(forBus: 0)))")
        startStallMonitor()
    }

    /// VPIO 打开后输入会变成多声道（实测 5ch）；AVAudioConverter 直接 5ch→mono 会静默产出
    /// 全零样本（识别永远为空），所以先按原始采样率混成 mono，再做 16k/16bit 转换。
    private func prepareConverter(_ inputFormat: AVAudioFormat) throws {
        guard let monoFormat = AVAudioFormat(commonFormat: .pcmFormatFloat32,
                                             sampleRate: inputFormat.sampleRate,
                                             channels: 1,
                                             interleaved: false),
              let outFormat = AVAudioFormat(commonFormat: .pcmFormatInt16,
                                            sampleRate: 16000,
                                            channels: 1,
                                            interleaved: true),
              let converter = AVAudioConverter(from: monoFormat, to: outFormat) else {
            throw NSError(domain: "VoiceAudioEngine", code: -2,
                userInfo: [NSLocalizedDescriptionKey: "无法创建音频转换器"])
        }
        lock.lock()
        self.converter = converter
        self.outFormat = outFormat
        self.monoFormat = monoFormat
        lock.unlock()
    }

    private func installTap(format: AVAudioFormat) {
        removeTapIfInstalled()
        engine.inputNode.installTap(onBus: 0, bufferSize: 3200, format: format) { [weak self] buffer, _ in
            self?.handle(buffer)
        }
        tapInstalled = true
    }

    private func removeTapIfInstalled() {
        guard tapInstalled else { return }
        engine.inputNode.removeTap(onBus: 0)
        tapInstalled = false
    }

    private func clearCaptureCallbacks() {
        lock.lock()
        onChunk = nil
        onLevel = nil
        onError = nil
        onStalled = nil
        lock.unlock()
    }

    /// 采集健康：1 秒一跳看 tap 有没有新 buffer。静音也有帧，连续没帧就是引擎/设备死了：
    /// 先就地重建一次（切耳机、休眠唤醒会让引擎自停），重建后还没帧才让上层收口。
    private func startStallMonitor() {
        stopStallMonitor()
        lastBuffersSeen = withStats { $0.buffers }
        stallTicks = 0
        rebuiltThisStall = false
        framesHealthySince = nil
        let timer = Timer.scheduledTimer(withTimeInterval: 1, repeats: true) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.tickStallMonitor()
            }
        }
        stallTimer = timer
    }

    private func stopStallMonitor() {
        stallTimer?.invalidate()
        stallTimer = nil
    }

    private func tickStallMonitor() {
        guard capturing else {
            stopStallMonitor()
            return
        }
        let buffers = withStats { $0.buffers }
        if buffers > lastBuffersSeen {
            lastBuffersSeen = buffers
            stallTicks = 0
            let now = Date()
            if framesHealthySince == nil { framesHealthySince = now }
            // 连续健康 5 秒才复位「本次停顿已重建」，同一次采集里还能再自愈下一次切设备；
            // 只凭一帧就复位会被掉线抖动的设备骗成无限重建（每轮都打断 TTS）
            if let since = framesHealthySince, now.timeIntervalSince(since) >= 5 {
                rebuiltThisStall = false
            }
            return
        }
        framesHealthySince = nil
        stallTicks += 1
        log("capture health: \(stallTicks)s 没有新 buffer")
        // 2 秒（两跳）一个 buffer 都没有才动：冷启动/唤醒后第一帧偶尔慢，别为 1 秒的抖动重建
        if stallTicks >= 2 {
            if !rebuiltThisStall {
                rebuiltThisStall = true
                stallTicks = 0
                onStalled?("麦克风没有出帧，正在重连")
                rebuildCapture()
                return
            }
            // 这次停顿已经重建过一次，还是没有帧：真死了，让上层收口，别让人继续说给空气听
            stopStallMonitor()
            let message = "麦克风没有声音了，请重新点麦克风"
            log("capture dead: giving up after rebuild")
            onStalled?(message)
            onError?(message)
        }
    }

    /// 引擎停机前把正在播的 TTS 按「被抢占」收尾：`engine.stop()` 之后已调度的 buffer
    /// 和完成回调都可能不再回来，不主动收尾会让上层 `isSpeaking` 挂死、麦克风门永远关着。
    private func interruptPlaybackForRebuild() {
        guard playbackActive else { return }
        if let owner = withLease({ $0.playbackOwner }) {
            _ = withLease { $0.endPlayback(owner) }
        }
        // 与 play() 的抢占同一套：作废旧代次，迟到的完成回调会被丢掉
        player.stop()
        playGeneration += 1
        let prior = playCompletion
        playCompletion = nil
        log("play interrupted by capture rebuild")
        prior?(true)
    }

    /// 重建采集图（设备/引擎被系统换掉后）。保留已累积的 pending / preroll / 统计，
    /// 只重开 VPIO、换 converter（采样率可能变了）、重装 tap、重启引擎。
    /// shortcut: TTS 播放被 engine.stop 打断的那一轮不会从头补，只按「被抢占」收尾。
    private func rebuildCapture() {
        guard capturing, !rebuilding else { return }
        rebuilding = true
        lastRebuildAt = Date()
        defer { rebuilding = false }
        log("capture rebuild: restart engine + VPIO")
        interruptPlaybackForRebuild()
        removeTapIfInstalled()
        engine.stop()
        // 设备级状态被系统换掉了：缓存标记不可信，清掉让 ensureGraph 重开两端
        inputVPIO = false
        outputVPIO = false
        releaseTask?.cancel()
        releaseTask = nil
        do {
            try ensureGraph()
            let inputFormat = engine.inputNode.inputFormat(forBus: 0)
            guard inputFormat.sampleRate > 0, inputFormat.channelCount > 0 else {
                throw VoiceAudioEngineError.inputUnavailable(device: Self.defaultInputDeviceName() ?? "未知设备")
            }
            try prepareConverter(inputFormat)
            installTap(format: inputFormat)
            try startEngineIfNeeded()
            lastBuffersSeen = withStats { $0.buffers }
            log("capture rebuilt: running=\(engine.isRunning) in=\(fmt(engine.inputNode.inputFormat(forBus: 0)))")
        } catch {
            log("capture rebuild failed: \(error.localizedDescription)")
            stopStallMonitor()
            onError?("麦克风重连失败：\(error.localizedDescription)")
        }
    }

    /// 停止采集，返回不足 200ms 的尾巴；调用方负责在发 end 之前把它发出去。
    /// 不是自己的采集 → 不碰设备（多 owner 下防止误停别人的录音）。
    @discardableResult
    func stopCapture(owner: ObjectIdentifier) -> Data? {
        guard withLease({ $0.endCapture(owner) }) else {
            // 空闲时这条路径天天走到（cancel / endContinuous），只在真有别人在采时留日志
            if withLease({ $0.captureOwner != nil }) {
                log("capture stop ignored: not the capture owner")
            }
            return nil
        }
        // 先摘 tap（此后音频线程不会再进来），再清回调，避免释放正在执行的闭包
        removeTapIfInstalled()
        stopStallMonitor()
        lock.lock()
        onChunk = nil
        onLevel = nil
        onError = nil
        onStalled = nil
        let tail = pending
        pending = Data()
        preroll = Data()
        lock.unlock()
        stopEngineIfIdle()
        let (buffers, framesOut, chunks) = withStats { ($0.buffers, $0.framesOut, $0.chunks) }
        log("capture stop: buffers=\(buffers) frames_out=\(framesOut) chunks=\(chunks) " +
            "tail=\(tail.count)B engineRunning=\(engine.isRunning)")
        return tail.isEmpty ? nil : tail
    }

    /// 播放期间（以及播放结束后的一段）门控麦克风。
    /// `flushPreroll=true` 用于打断：把门控期间攒下的真实音频立即冲给 ASR。
    ///
    /// 门控**只对当前采集 owner 生效**（`isGatedLocked`）：播报方与采集方是同一路时才压麦。
    /// 这样别的 service 遗留的门（例如它被销毁时没收干净）永远不会把新采集闷哑。
    func setGated(_ value: Bool, owner: ObjectIdentifier, flushPreroll: Bool = false) {
        lock.lock()
        let wasGated = isGatedLocked()
        if value {
            gateOwners.insert(owner)
        } else {
            gateOwners.remove(owner)
        }
        let nowGated = isGatedLocked()
        let changed = wasGated != nowGated
        var flush: Data?
        let prerollBytes = preroll.count
        if !nowGated {
            if flushPreroll { flush = preroll }
            preroll = Data()
        }
        let chunkSink = onChunk
        lock.unlock()
        if changed || flush != nil {
            log("gate=\(nowGated) changed=\(changed) flush=\(flush?.count ?? 0)B preroll=\(prerollBytes)B")
        }
        if let flush, !flush.isEmpty { chunkSink?(flush) }
    }

    /// 当前采集 owner 是否被门控（调用方需持有 `lock`）
    private func isGatedLocked() -> Bool {
        guard let owner = lease.captureOwner else { return false }
        return gateOwners.contains(owner)
    }

    /// 播放整段 mp3；`completion` 在播放结束（或被 stopPlayback 打断）时回到主线程。
    /// 另一路 TTS 正在播时**抢占**：被抢方 completion 收 `interrupted=true`，自己收尾
    /// （以前两份引擎会同时念，音频叠在一起）。
    func play(_ data: Data, owner: ObjectIdentifier,
              completion: @escaping @Sendable (_ interrupted: Bool) -> Void) throws {
        try ensureGraph()
        let url = FileManager.default.temporaryDirectory
            .appendingPathComponent("voice-tts-\(UUID().uuidString).mp3")
        try data.write(to: url)
        defer { try? FileManager.default.removeItem(at: url) }

        let file = try AVAudioFile(forReading: url)
        let buffer = try Self.readBuffer(file: file, target: playbackFormat)
        try startEngineIfNeeded()
        // 抢占：先作废旧代次再 stop，旧 completion 不会被当成正常播完
        if withLease({ $0.beginPlayback(owner) }) != nil {
            log("play preempted another owner")
            player.stop()
            playGeneration += 1
            let prior = playCompletion
            playCompletion = nil
            prior?(true)
        }
        player.stop()
        playGeneration += 1
        let generation = playGeneration
        playCompletion = completion
        player.scheduleBuffer(buffer, at: nil, options: []) { [weak self] in
            Task { @MainActor in
                guard let self, generation == self.playGeneration else { return }
                self.markPlaybackFinished(owner: owner)
                completion(false)
            }
        }
        player.play()
        log("play start: mp3=\(data.count)B frames=\(buffer.frameLength) engineRunning=\(engine.isRunning)")
    }

    /// 播完一个 buffer：清播放标志并释放 engine（采集还开着时保持运行）。
    /// 不在这里调 `player.stop()`：stop 会再次触发完成回调，造成递归。
    private func markPlaybackFinished(owner: ObjectIdentifier) {
        if withLease({ $0.endPlayback(owner) }) {
            playCompletion = nil
        }
        stopEngineIfIdle()
    }

    /// 只停自己那一路播放；不是自己的播放不动（多 owner 下防止误掐别人的朗读）。
    func stopPlayback(owner: ObjectIdentifier) {
        guard withLease({ $0.endPlayback(owner) }) else {
            // 没人播时这是常态（stopSpeaking 会常调），只在真有别人在播时留一行
            if withLease({ $0.playbackOwner != nil }) { log("play stop ignored: not the playback owner") }
            return
        }
        playCompletion = nil
        // 这一代的完成回调随 stop 触发，代次一加就作废（状态已在这里收拾完）
        playGeneration += 1
        player.stop()
        stopEngineIfIdle()
        log("play stop: engineRunning=\(engine.isRunning)")
    }

    // MARK: 内部

    private func ensureGraph() throws {
        if !graphReady {
            engine.attach(player)
            engine.connect(player, to: engine.mainMixerNode, format: playbackFormat)
            graphReady = true
        }
        // VPIO 必须在装 tap 之前开，且 input/output 都开
        let enabling = !inputVPIO || !outputVPIO
        if !inputVPIO {
            do {
                try engine.inputNode.setVoiceProcessingEnabled(true)
                inputVPIO = true
                log("vpio input enabled")
            } catch {
                // input 开不起来本轮就废了，但之前开着的 output 端不能跟着没人关
                scheduleDeviceRelease()
                throw NSError(domain: "VoiceAudioEngine", code: -3, userInfo: [
                    NSLocalizedDescriptionKey: "无法开启回声消除：\(error.localizedDescription)"
                ])
            }
        }
        if !outputVPIO {
            do {
                try engine.outputNode.setVoiceProcessingEnabled(true)
                log("vpio output enabled")
            } catch {
                // 只有 input 开也能工作，但残留回声会更多。这里只记日志：`onError` 在
                // VoiceChatService 里等于「终止整轮语音」，为一个可降级的能力报上去只会把会话打掉。
                log("vpio output failed: \(error.localizedDescription)")
            }
            // 开失败也记成「已尝试」：不重试（每次开都会失败、只刷日志），释放时照样调一次 disable
            outputVPIO = true
        }
        if enabling {
            releaseAttempts = 0
            // 兜底：调用方拿到 graph 后可能就地抛错（麦克风不可用、engine.start 失败），
            // 那些路径不会走 stopCapture/stopPlayback，先挂一次释放，真启动起来时会被取消。
            scheduleDeviceRelease()
            log("graph ready: in=\(fmt(engine.inputNode.inputFormat(forBus: 0))) out=\(fmt(engine.outputNode.inputFormat(forBus: 0)))")
        }
    }

    private func startEngineIfNeeded() throws {
        releaseTask?.cancel()
        releaseTask = nil
        guard !engine.isRunning else { return }
        engine.prepare()
        do {
            try engine.start()
        } catch {
            // 起不来也要把 VPIO 还回去，否则整机音量一直压着
            scheduleDeviceRelease()
            let device = Self.defaultInputDeviceName() ?? "未知设备"
            throw NSError(domain: "VoiceAudioEngine", code: -7, userInfo: [
                NSLocalizedDescriptionKey: "音频引擎启动失败（当前输入：\(device)）：\(error.localizedDescription)"
            ])
        }
        log("engine started: running=\(engine.isRunning) in=\(fmt(engine.inputNode.inputFormat(forBus: 0)))")
    }

    private func stopEngineIfIdle() {
        guard !capturing, !playbackActive else { return }
        if engine.isRunning {
            engine.stop()
            releaseAttempts = 0   // 新的空闲周期：失败重试重新计数
            log("engine stopped")
        }
        scheduleDeviceRelease()
    }

    /// 语音条开着时钉住 VPIO（不释放）：释放后再开要重建音频图，
    /// 按下/开口的头几十~几百毫秒会进不了 tap，短句可能被判「说话时间太短」。
    /// 关掉后交给空闲释放（`deviceReleaseDelay` 后还回去）。
    /// 按 owner 记账：ptt 退出只清自己的 pin，不会把视图那套的钉住清掉。
    func setVoiceBarOpen(_ open: Bool, owner: ObjectIdentifier) {
        withLease { $0.setVoiceBar(owner, open: open) }
        if withLease({ $0.voiceBarOpen }) {
            releaseTask?.cancel()
            releaseTask = nil
        } else {
            scheduleDeviceRelease()
        }
    }

    /// 空闲后把 VPIO 关掉，否则系统输出一直停在低声压的 AEC 通道上
    /// （别的 app 声音变小发闷，蓝牙耳机可能掉到通话档）。
    ///
    /// 延迟取 8 秒而不是 3 秒：重建音频图要几百毫秒，冷启动那一下会让「按下立刻说」
    /// 吞掉开头几个字。8 秒能覆盖「连着说几句」的间隔，正常不再用之后又能及时把
    /// 系统输出还回去（3 秒时第二句话仍常常要吃重建）。
    private let deviceReleaseDelay: TimeInterval = 8

    private func scheduleDeviceRelease() {
        releaseTask?.cancel()
        releaseTask = nil
        guard !withLease({ $0.voiceBarOpen }) else { return }
        let delay = deviceReleaseDelay
        releaseTask = Task { @MainActor [weak self] in
            try? await Task.sleep(for: .seconds(delay))
            guard !Task.isCancelled, let self else { return }
            self.releaseDevice()
        }
    }

    private func releaseDevice() {
        releaseTask = nil
        // 别的 owner 还在采/播：这时候关 VPIO 会把它的引擎一起停掉（docs/bugs/063），
        // 顺延到下一次空闲（最后一个使用者停止时会重新排这个定时器）
        guard withLease({ $0.canReleaseDevice }) else {
            scheduleDeviceRelease()
            return
        }
        guard inputVPIO || outputVPIO else { return }
        if inputVPIO {
            do {
                try engine.inputNode.setVoiceProcessingEnabled(false)
                inputVPIO = false
            } catch {
                log("vpio input release failed: \(error.localizedDescription)")
            }
        }
        if outputVPIO {
            do {
                try engine.outputNode.setVoiceProcessingEnabled(false)
                outputVPIO = false
            } catch {
                // 标记照样清：留着 true 会让 ensureGraph 永不重开输出端 AEC，
                // 而下一轮空闲还会再试一次 disable（失败只刷一行日志）
                outputVPIO = false
                log("vpio output release failed: \(error.localizedDescription)")
            }
        }
        if !inputVPIO && !outputVPIO {
            releaseAttempts = 0
            log("vpio released: ok=true engineRunning=\(engine.isRunning)")
            return
        }
        releaseAttempts += 1
        log("vpio release failed: attempt=\(releaseAttempts)")
        if releaseAttempts < 3 { scheduleDeviceRelease() }
    }

    private func handle(_ buffer: AVAudioPCMBuffer) {
        // 回调会在 stopCapture 里被清空：音频线程取一次快照，不和主线程抢同一个变量
        lock.lock()
        let chunkSink = onChunk
        let levelSink = onLevel
        let errorSink = onError
        // converter / 格式在重建时会换掉：和回调一起在锁内取快照，别和主线程抢
        let converter = self.converter
        let outFormat = self.outFormat
        let monoFormat = self.monoFormat
        lock.unlock()
        guard let converter, let outFormat, let monoFormat else { return }
        let bufferIndex = withStats { s -> Int in
            s.buffers += 1
            return s.buffers
        }
        let source: AVAudioPCMBuffer
        if buffer.format.channelCount > 1 {
            guard let mono = Self.downmixToMono(buffer, format: monoFormat) else {
                // 混 mono 失败也要记 empty，否则统计会显示「有 buffer、empty=0、chunks 不涨」
                withStats { $0.emptyOut += 1 }
                statsLog(level: nil, gated: nil)
                return
            }
            source = mono
        } else {
            source = buffer
        }
        let ratio = outFormat.sampleRate / source.format.sampleRate
        let capacity = AVAudioFrameCount(Double(source.frameLength) * ratio) + 32
        guard let out = AVAudioPCMBuffer(pcmFormat: outFormat, frameCapacity: capacity) else {
            withStats { $0.emptyOut += 1 }
            statsLog(level: nil, gated: nil)
            return
        }

        var supplied = false
        var error: NSError?
        let status = converter.convert(to: out, error: &error) { _, outStatus in
            if supplied {
                outStatus.pointee = .noDataNow
                return nil
            }
            supplied = true
            outStatus.pointee = .haveData
            return source
        }
        if status == .error {
            if let error {
                log("convert error: \(error.localizedDescription) (buffers=\(bufferIndex))")
                errorSink?(error.localizedDescription)
            }
            statsLog(level: nil, gated: nil)
            return
        }
        guard out.frameLength > 0, let samples = out.int16ChannelData?[0] else {
            withStats { $0.emptyOut += 1 }
            statsLog(level: nil, gated: nil)
            return
        }

        let frameCount = Int(out.frameLength)
        withStats { $0.framesOut += frameCount }
        let data = Data(bytes: samples, count: frameCount * MemoryLayout<Int16>.size)

        var levelValue: Float = 0
        if let levelSink {
            var sum = 0.0
            for i in 0..<frameCount {
                let v = Double(samples[i]) / 32768
                sum += v * v
            }
            // 说话人的 RMS 通常在 0.02~0.2，×4 让波纹与打断检测都有可用幅度
            let rms = (sum / Double(frameCount)).squareRoot()
            levelValue = Float(min(1, rms * 4))
            levelSink(levelValue)
        }

        lock.lock()
        let isGated = isGatedLocked()
        if isGated {
            preroll.append(data)
            if preroll.count > prerollLimit {
                preroll.removeFirst(preroll.count - prerollLimit)
            }
            // 门控期不能断流：豆包 8 秒收不到音频包会主动断开（错误码 45000081），
            // 表现为播报到一半「识别失败」。这里按原节拍补等长静音保活。
            pending.append(Data(count: data.count))
        } else {
            pending.append(data)
        }
        var chunks: [Data] = []
        while pending.count >= 6400 {
            chunks.append(Data(pending.prefix(6400)))
            pending.removeFirst(6400)
        }
        lock.unlock()
        withStats { $0.chunks += chunks.count }
        for chunk in chunks { chunkSink?(chunk) }
        statsLog(level: levelValue, gated: isGated)
    }

    /// 多声道（VPIO 输入）混成单声道 float。直接丢给 AVAudioConverter 做 5ch→mono 会得到全零。
    /// shortcut: 逐声道取平均（本机 VPIO 的 5 路是同一路信号）；若某些设备各声道内容不同导致音量偏小，
    /// 改成「取能量最大的那一路」。
    private static func downmixToMono(_ buffer: AVAudioPCMBuffer, format: AVAudioFormat) -> AVAudioPCMBuffer? {
        let frames = Int(buffer.frameLength)
        let channels = Int(buffer.format.channelCount)
        guard frames > 0, channels > 0,
              let out = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: buffer.frameLength),
              let dst = out.floatChannelData?[0] else { return nil }
        out.frameLength = buffer.frameLength
        let scale = 1 / Float(channels)
        if let src = buffer.floatChannelData {
            for i in 0..<frames {
                var sum: Float = 0
                for ch in 0..<channels { sum += src[ch][i] }
                dst[i] = sum * scale
            }
        } else if let src = buffer.int16ChannelData {
            for i in 0..<frames {
                var sum: Float = 0
                for ch in 0..<channels { sum += Float(src[ch][i]) / 32768 }
                dst[i] = sum * scale
            }
        } else {
            return nil
        }
        return out
    }

    /// 每 2 秒一行采集统计：区分「tap 没回调」「转换出 0 帧」「门控把帧吃了」。
    private func statsLog(level: Float?, gated: Bool?) {
        let now = Date()
        let line: String? = withStats { s in
            guard now.timeIntervalSince(s.lastLog) >= 2 else { return nil }
            s.lastLog = now
            let levelText = level.map { String(format: "%.3f", $0) } ?? "-"
            let gatedText = gated.map(String.init) ?? "-"
            return "capture stats: buffers=\(s.buffers) frames_out=\(s.framesOut) chunks=\(s.chunks) " +
                "empty=\(s.emptyOut) level=\(levelText) gated=\(gatedText)"
        }
        if let line { log(line) }
    }

    private func log(_ message: String) {
        VoiceAudioEngine.logSink?(message)
    }

    /// 当前默认输入设备名（macOS）：用户报「蓝牙耳机没电了但系统还把它当默认输入」，
    /// 提示里点名才说得清该去切哪个设备。
    private static func defaultInputDeviceName() -> String? {
        #if os(macOS)
        var deviceID = AudioDeviceID(0)
        var size = UInt32(MemoryLayout<AudioDeviceID>.size)
        var address = AudioObjectPropertyAddress(
            mSelector: kAudioHardwarePropertyDefaultInputDevice,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        guard AudioObjectGetPropertyData(AudioObjectID(kAudioObjectSystemObject), &address,
                                         0, nil, &size, &deviceID) == noErr,
              deviceID != AudioDeviceID(kAudioObjectUnknown) else { return nil }
        var name: CFString = "" as CFString
        var nameSize = UInt32(MemoryLayout<CFString>.size)
        var nameAddress = AudioObjectPropertyAddress(
            mSelector: kAudioObjectPropertyName,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        guard AudioObjectGetPropertyData(deviceID, &nameAddress, 0, nil, &nameSize, &name) == noErr
        else { return nil }
        let text = name as String
        return text.isEmpty ? nil : text
        #else
        return nil
        #endif
    }

    private func fmt(_ format: AVAudioFormat) -> String {
        "\(Int(format.sampleRate))Hz/\(format.channelCount)ch/\(format.isInterleaved ? "interleaved" : "planar")"
    }

    /// 把解码后的音频整段读进内存，必要时重采样到播放格式。
    private static func readBuffer(file: AVAudioFile, target: AVAudioFormat) throws -> AVAudioPCMBuffer {
        let source = file.processingFormat
        guard let input = AVAudioPCMBuffer(pcmFormat: source,
                                           frameCapacity: AVAudioFrameCount(file.length)) else {
            throw NSError(domain: "VoiceAudioEngine", code: -4,
                userInfo: [NSLocalizedDescriptionKey: "无法创建音频缓冲"])
        }
        try file.read(into: input)
        if source == target { return input }

        guard let converter = AVAudioConverter(from: source, to: target) else {
            throw NSError(domain: "VoiceAudioEngine", code: -5,
                userInfo: [NSLocalizedDescriptionKey: "无法转换语音格式"])
        }
        let ratio = target.sampleRate / source.sampleRate
        guard let output = AVAudioPCMBuffer(pcmFormat: target,
                                            frameCapacity: AVAudioFrameCount(Double(input.frameLength) * ratio) + 64) else {
            throw NSError(domain: "VoiceAudioEngine", code: -6,
                userInfo: [NSLocalizedDescriptionKey: "无法创建播放缓冲"])
        }
        var supplied = false
        var error: NSError?
        converter.convert(to: output, error: &error) { _, status in
            if supplied {
                status.pointee = .endOfStream
                return nil
            }
            supplied = true
            status.pointee = .haveData
            return input
        }
        if let error { throw error }
        return output
    }
}

/// 采集被拒：另一路（双 ⌘ 按住说话 / 连续对话）正占着麦克风。
/// 上层转成「正在语音输入，请先松手」，不要报成「麦克风采集失败」（见 docs/bugs/063）。
enum VoiceAudioEngineError: LocalizedError, Equatable {
    case busy
    /// 默认输入设备不可用（蓝牙耳机没电/断开但系统仍选着它、或输入格式为 0）
    case inputUnavailable(device: String)

    var errorDescription: String? {
        switch self {
        case .busy: return "麦克风正被另一路语音输入占用"
        case .inputUnavailable(let device):
            return "输入设备「\(device)」不可用（可能没电、被占用或已断开），" +
                "请在系统设置 → 声音 → 输入里切回内置麦克风再试"
        }
    }
}
