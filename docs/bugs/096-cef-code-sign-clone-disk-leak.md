# 096 · CEF code_sign_clone 无清理导致磁盘持续被占满

- 发现：2026-12-15（清理磁盘时）；2026-12-17 定位真实来源（CEF / Chromium 运行时）
- 影响：macOS 客户端（内嵌 CEF / Chromium）与 UI 测试工具链。所有启动的 CEF 版 xhanHelper 都会创建；UI 测试反复启停、常强杀，放大最明显

详细汇报（含清理时机详解、前后对比与验收）：[096-cef-code-sign-clone-disk-leak.html](./096-cef-code-sign-clone-disk-leak.html)

## 表现

- 本机磁盘可用空间从 40G+ 一路降到 16G（93% 满）；清缓存后仍然回不来。
- `$TMPDIR/../X/` 下堆了 **286 个 `*.code_sign_clone` 顶层目录**，`du` 逻辑大小 **332G**。其中单个 slug
  `xhanx.cn.xHelperMac.dev.uitest-probe.code_sign_clone` 就有 282 个 `code_sign_clone.XXXXXX` 克隆、124G 逻辑大小。
- 删除这些目录后 `df` 实测释放约 **25G**（可用空间 16G → 41G，使用率 93% → 80%）；逻辑大小和实际释放的差距来自 APFS 写时复制共享块。
- 2026-12-17 复查：`X/` 下又出现 1 个 `xhanx.cn.xHelperMac.code_sign_clone` 目录（内部 2 个 clone、共 826M），来自正在运行的
  `/Applications/xhanHelper.app`。说明不补清理机制会持续重新累积。

## 根因

1. **来源不是 `codesign` / `xcodebuild` 签名，而是内嵌 CEF / Chromium 的 `CodeSignCloneManager`。**
   CEF framework 二进制里可见 `chrome/browser/mac/code_sign_clone_manager.mm`、`CodeSignCloneManager`、
   `code-sign-clone-cleanup`、`kMacAppCodeSignClone` 及指标 `Mac.AppCodeSignClone*`；克隆目录内是
   `code_sign_clone.XXXXXX/<App>.app.bundle`（带 `_CodeSignature/CodeResources` 的完整 bundle），主可执行文件硬链接回原 App。
2. **它在 App 每次启动时创建一份，用于保持代码签名有效。**
   在 macOS staged update 场景下，运行中的进程在磁盘上的原 App 被更新/替换后，仍需一个“启动时的自己”供静态/动态代码签名校验和访问
   in-use 文件；每个实例启动都会新建自己的 APFS 写时复制克隆，即使已存在一份。目录名用 `.app.bundle` 是为了避免 LaunchServices
   把克隆注册成第二份 App。刚创建时共享块几乎不占实盘，但 App 被重建覆盖后，旧克隆会钉住旧版本的数据块，长期累积就占实盘。
3. **生命周期只覆盖“正常退出”。**
   正常退出时 Chromium 析构会启动 cleanup helper（`--type=code-sign-clone-cleanup`），等父进程退出后删除自己的克隆；
   强杀 / 超时 / 崩溃不会运行析构、helper 不启动，克隆就留在 `$TMPDIR/X/`。macOS 对该目录只在重启时清、不周期清；
   本机连续开机多天，UI 测试又反复启停并经常收进程，于是累积到 286 个目录。
4. **UI 测试工具链此前没有清理路径。**
   `adapter.cleanup_slug` 只收进程并删数据根 / 日志根；`clean.py` / `clean.sh` 不扫 `$TMPDIR/../X`。
5. **清理时机不能绑在签名后。**
   构建 / 签名发生在测试 App 启动之前：签完时本轮克隆还没产生；一个 job 可能多次启动 App，每次启动各 +1；日常直接启动
   xhanHelper 更不经过构建/签名脚本；且同一 bundle id 的实例还在运行时删克隆可能影响其代码签名校验。正确时机是绑**测试实例生命周期结束**
   （进程退出后再删整个 slug 目录），而不是 `codesign` / `xcodebuild` 之后。

## 最终方案（2026-12-17 已实施）

- **主清理点：`adapter.cleanup_slug(slug)`**。收残留测试 App / CEF helper 后轮询等进程退出（最多 2s；活跃判定
  pgrep 失败按 fail-closed），删除数据根/日志根 + 该 slug 的
  `$TMPDIR/../X/xhanx.cn.xHelperMac.dev.<slug>.code_sign_clone` 整个目录 +
  `$TMPDIR/<同 bundle id>.chromium_chrome_url_fetcher_*`；实例仍活跃时保留克隆/临时目录并告警。
  由 `run_uitest.sh` 退出 trap、coordinator 正常退出/重跑/超时、daemon 清理钩子（cancel / timeout /
  interrupted / 重启恢复）自动调用。路径由 `targets/xhan_helper/config.py` 提供
  （`sign_clone_root(slug)`、`system_temp_dir()`：worker TMPDIR 指向分支 tmp 时用
  `XHAN_UITEST_SYSTEM_TMPDIR` 保留真实系统临时根；daemon 缺 TMPDIR 时回退 `getconf DARWIN_USER_TEMP_DIR`）。
- **全局兜底：`clean.py`**（`make uitest-clean`）。只匹配测试实例前缀
  `xhanx.cn.xHelperMac.dev.*.code_sign_clone` 与同前缀 url_fetcher 目录，支持 `--dry-run` 先列数量/大小；
  跳过仍有活跃 `--test-instance <slug>` 进程的目录，测试脚本运行中默认拒绝（`--force` 才继续，活跃实例仍跳过）。
  不整删 `$TMPDIR/X`；不碰生产 `xhanx.cn.xHelperMac.code_sign_clone`、Chrome 等其他 App 的克隆，也不删正在运行的实例的克隆。
- **不盲目关闭 Chromium feature** `MacAppCodeSignClone`（它服务于签名/更新保护，CEF 下能否安全关闭未验证）；
  不只依赖正常退出的 cleanup helper（测试会强杀）。
- **同轮发现的相关问题（本分支一并修复）**：
  - 默认 `clean.py` 不再删整个 `~/Library/Caches/xhanHelper-uitest`：保留共享 SourcePackages/settings 与
    daemon `locks/`；CEF 共享缓存默认保留，`--all` 显式才额外清 CEF 缓存与当前 worktree DerivedData；
  - TMPDIR 残留纳入清理：`peekaboo-see`、`xh-cef-fingerprint-probe`、`xh-cef-devtools-probe`、
    测试前缀 `chromium_chrome_url_fetcher_*`；worker `TMPDIR` 指向分支 `.opencode/uitest/tmp/` 并在 run 前/后清空；
  - 分支固定工作区：后端二进制单份覆盖（`xhan-helper` + `xhan-helper.key`，清旧 `<key>/` 目录）；报告留最新
    1 份 + `latest` 软链（`clean.py --runs-only` 与 coordinator/run_uitest 维持）；每分支默认 **4G** 预算
    （`branch_budget_gb` / `XHAN_UITEST_BRANCH_BUDGET_GB`），`workspace.py enforce` 按
    tmp → 旧报告 → 后端缓存 → DerivedData 清到预算内，仍超拒绝开跑；`uitestd status --disk [--json]` 展示各
    worktree 占用/预算/分项；
  - `clean.sh` 默认行为与文档同步更新（README / uitestd.md / design.md / 汇报 HTML）。
- **测试**：`tests/xhan_helper/test_clean.py`（覆盖实例清理/活跃保护/系统临时根覆盖/默认与 `--all` 清理/
  skip 活跃/`--runs-only`/预算顺序与 dry-run/预算配置与 latest 链接/`status --disk`）、
  `test_build_cache.py`（单份缓存 key 校验）、`test_coordinator.py`（worker TMPDIR 与系统临时根保留）、
  `test_manifest.py`/`baseline/suite.json` 同步。实现文件：`targets/xhan_helper/{config,adapter,clean,workspace,
  build_cache}.py`、`drivers/{coordinator,uitestd,catalog}.py`、`run_uitest.sh`、`run_parallel.sh`、`clean.sh`、
  `Makefile`、`CASES.md`、`baseline/suite.json`。

## 复发自查

- 跑完一个会启动测试 App 的 job（正常 / 取消 / 超时 / daemon 重启恢复各一次），该 slug 对应的 `.code_sign_clone` 目录应不存在，残留测试 App 为 0。
- 正在运行的 App（生产 `/Applications/xhanHelper.app` 或仍有活跃 `--test-instance <slug>` 进程的测试实例）的克隆不得被清理；清理后 App 正常运行。
- `make uitest-clean --dry-run`（`clean.sh --dry-run`）只列测试前缀克隆/残留与旧 run，不列共享 SourcePackages/CEF/daemon locks；
  `uitestd status --disk` 显示当前分支 ≤ 预算；超预算时 run 前日志打印清理动作。
- 同一分支连续跑两次完整构建 + 测试：第二次不再新增持久占用（稳态约 1.5G、每分支 ≤ 4G）。
- 单测覆盖 `cleanup_slug` 清对应目录、活跃进程保护、`clean.py` dry-run/前缀过滤、`clean.sh` 不删 locks/SourcePackages、
  预算清理顺序、`status --disk`。
