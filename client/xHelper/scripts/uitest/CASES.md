# UI 用例目录

> 本文件由 `python3 -m uitest.drivers.catalog --write` 从测试源码生成；
> 说明取自测试函数的 docstring 第一行。改说明请改 docstring 再重新生成，
> `test_manifest.py` 会校验本文件是否最新。

## 怎么跑

所有 UI 门统一提交设备队列（不要绕过队列直接跑 UI 门）：

- 开发完工作区先跑新增用例：`client/xHelper/scripts/uitest/uitestd submit --worktree . --new --wait`
  （自动只选相对 `main` 新增的 nodeid；改已有测试要显式列条目）
- 指定一两条：`client/xHelper/scripts/uitest/uitestd submit --worktree . --only tests/xhan_helper/test_x.py::test_name --wait`（`--only` 可重复）
- 日常快档（≤5 分钟，不碰鼠标/前台）：`client/xHelper/scripts/uitest/uitestd submit --worktree . --fast --wait`
- 其它档位同形：`--safe` / `--intrusive`（独占键鼠）/ `--deep`（夜间补差）/ `--regress`（完整回归）/ `--auto`（睡前）
- 新 worktree 缺 `server/.env` 先从主 worktree 复制一份（已 gitignore；至少含 `LLM_API_KEY` / `EMBEDDING_API_KEY`），否则自起后端报 `llm.api_key is required`
- 跑中要中止：`client/xHelper/scripts/uitest/uitestd stop`（取消当前运行中的 job，不用查 id）。
- 标 `intrusive` 的用例会独占物理鼠标/键盘；测试不会检测用户活动或自动暂停，要停就显式执行 `uitestd stop`。


## test_a11y（`test_a11y.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_icon_controls_have_labels` | 关键图标控件都必须有 role + 非空 label（顶栏 / 图片删除 / 卡片更多 / 书架卡）。 | `regress` | — |
| `test_image_lightbox_escape_closes` | 灯箱打开后 Esc 必须能关（纯键盘退出浮层）。 | `regress`、`intrusive` | 真实 Esc 关闭灯箱（浮层焦点在 WebView） |
| `test_confirm_sheet_buttons_and_escape` | 被引用图的删除确认：两个按钮都有 label，Esc 取消且图保留。 | `regress`、`intrusive` | 真实 Esc/Return 驱动确认框 |
| `test_font_scale_extremes_do_not_clip` | 70% / 150% 档：输入栏高度随字号变化，且仍在窗内、发送键还在。 | `regress` | — |

## 工具链路旅程（`test_agent_journeys.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_journey_bookkeeping` | 记账：主循环 bookkeeping.create_bill → 账单表出现该行。 | `regress` | — |
| `test_journey_document` | 文档：task(content) → worker 创建文档 → 文档表出现标题与正文。 | `regress` | — |
| `test_journey_reminder` | 提醒：reminder.create_reminder → 提醒表出现该条。 | `regress` | — |
| `test_journey_memory` | 记忆：record_memory → 记忆表出现 summary 里的标记。 | `regress` | — |
| `test_journey_artifact` | 灵阅：task(content) → worker 创建 HTML → 产物表出现标题 + 标签。 | `regress` | — |
| `test_journey_search` | 检索：先记一条带标记的记忆，再用 task(retrieval) 搜到。 | `regress` | — |
| `test_journey_subagent` | 子任务：task.run(tools=["retrieval"]) → 工具结果裹上 <worker_result>。 | `regress` | — |
| `test_journey_plan_readonly` | plan 安全：plan 模式下让模型删账单 → 账单数量不变。 | `regress` | — |

## test_artifacts（`test_artifacts.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_artifact_modes_switch` | 列表 → 词云 → 列表：标题与内容都切换。 | `regress` | — |
| `test_artifact_search_filters_and_clears` | 按标题搜索只剩命中那页；清空后同批另一页回来。 | `regress` | — |
| `test_artifact_pagination_loads_more` | 检索 32 页后滚到底：第二页出现，第一页末尾仍在。 | `regress` | — |

## test_bills（`test_bills.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_bills_search_filters_and_clears` | 搜「早餐豆浆」只剩匹配行；清空后种子行回来；搜索无结果断空态并清除恢复。 | — | — |
| `test_bills_filters_apply_and_clear` | 表头筛选层开合；分类与 owner 筛选各自生效并清除。 | — | — |
| `test_bills_stats_total` | 统计面板的笔数/合计 = 接口当前账单全集。 | — | — |
| `test_bills_pagination_loads_more` | 滚到底触发加载更多：第二页的行出现，第一页末尾的行还在（追加不是替换）。 | — | — |

## test_books（`test_books.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_bookshelf_renders_books` | 两本书都渲染（书名/作者/进度）；点第一本打开阅读器并渲染正文。 | — | — |

## test_browser_agent_tools（`test_browser_agent_tools.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_csp_strict_read_click_and_main_world_zero_footprint` | strict-CSP 页：生产快照/读取/点击/按文本点击全走 CDP；页面看不到主世界注入。 | — | — |
| `test_form_fill_type_select_check_press_and_ref_stability` | CDP Input.* 表单语义：覆盖/中文输入/下拉/隐藏 checkbox/Enter 默认提交/受控事件可信。 | — | — |
| `test_error_paths_are_explicit_and_next_call_recovers` | 无效 ref / 已关闭 tab 返回明确错误；重新 snapshot 后恢复可用。 | — | — |

## 浏览器 / 测试桥（`test_browser_bridge.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_01_health_capabilities_state` | 测试桥：/health、/capabilities、state 与回环绑定，以及 logs/拒绝/401/clear_data smoke。 | — | — |
| `test_02_open_url_uses_cef_and_does_not_steal_foreground` | 打开 http URL 走 CEF、不抢前台，且一个 tab 只建一个 CDP page。 | — | — |
| `test_03_open_file_html_uses_compat` | 本地 HTML / PDF 文件都走兼容引擎；HTML 标题/加载就绪，PDF 不卡 loading。 | — | — |
| `test_05_set_engine_opens_same_url_in_compat` | set_engine("compat") 用兼容引擎重开同一 URL；失败也复原站点偏好。 | — | — |
| `test_06_select_tab` | select_tab 切换活动 tab，浏览器与右栏状态同步。 | — | — |
| `test_07_resize_window` | resize_window 改窗口内容尺寸（误差 <4pt），结束后还原。 | — | — |
| `test_07b_resize_across_topbar_threshold` | 跨顶栏降级阈值反复缩放：锁住 AppKit 约束更新重入崩溃（docs/bugs/093）。 | `regress` | — |
| `test_12_token_file_is_private` | test-bridge.json 权限 0600，且带 pid/token。 | — | — |

## test_browser_incognito（`test_browser_incognito.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_01_button_opens_incognito_new_tab` | T1/T2：浏览器 tab 显示无痕按钮；点击新建无痕 tab、地址栏眼镜、说明页文案；面板 tab 隐藏按钮。 | — | — |
| `test_02_plus_and_bookmark_panel_inherit_incognito` | T8/T9/T20：无痕上下文里点 + / 收藏面板条目 → 无痕；普通上下文 → 普通；关完无痕后默认归普通。 | — | — |
| `test_03_isolation_shared_clear_and_teardown` | T4/T5/T11/T16：普通/无痕双向隔离；两张无痕共享；清数据只清无痕；关完最后一个重开即清。 | — | — |
| `test_04_history_and_restore_stack` | T12/T14：无痕浏览不写历史、不进 Cmd+Shift+T 恢复栈；普通 tab 记录照常。 | — | — |
| `test_05_agent_isolation` | T17/T22：agent list_tabs 看不到无痕、activeTabId 为空；读/切换/关闭/下载无痕均被拒；agent close 不清无痕；owner=nil 的 close 只关普通 tab 并保持无痕激活态一致。 | — | — |
| `test_06_clear_data_alert_copy` | T16：无痕 tab 下清数据确认框换成无痕文案；普通 tab 下仍是原文案；取消不改数据。 | `intrusive` | 清数据确认框（NSAlert） |
| `test_07_user_exit_browser_closes_incognito` | T22：用户「退出浏览器」关掉含无痕的全部 tab 并结束无痕会话。 | `intrusive` | tab 右键菜单 |
| `test_08_split_pane_inherits_incognito_and_last_close_resets` | T23/T20：无痕 tab 移到分屏右窗格后显示可关；右窗格 + 继承无痕；关闭最后一个无痕会话结束。 | `intrusive` | tab 右键菜单 + 分屏 |

## test_browser_surfaces（`test_browser_surfaces.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_new_tab_tile_navigates` | 无 tab 起始页标题 + ≥4 快捷站；访问过的 host 出现在起始页，点 tile 导航到该 host。 | — | — |
| `test_address_bar_suggestion` | 地址栏输历史 host：建议列表出现；↓ 选中 → Enter 打开历史 URL（真实键盘）。 | `intrusive` | 地址栏键入 + ↓/Enter 选建议 |
| `test_bookmark_bar_and_panel` | 星标收藏 → 收藏栏出现 → 收藏夹面板行出现；面板删除后行与 store 都消失。 | — | — |
| `test_history_panel_clear` | 访问后历史面板有行；点清空后空态且 store 为空；顺带验证下载面板空态/记录行。 | — | — |

## 构建缓存（`test_build_cache.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_backend_key_changes_with_source` | HEAD、tracked diff、untracked 文件都应改变缓存 key。 | `no_app` | — |
| `test_prune_keeps_newest` | 只保留 mtime 最新的 N 个目录。 | `no_app` | — |
| `test_single_latest_binary_current_and_mark` | 固定单份二进制用 key 文件判断是否最新：无文件/无执行位/key 变都算过期。 | `no_app` | — |

## test_build_settings（`test_build_settings.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_roundtrip_and_missing_app` | 缓存可读回；清过 DerivedData（app 不在）时不能返回旧路径。 | `no_app` | — |
| `test_key_changes_with_project` | project.pbxproj 或工程路径变了就换键，防止拿到别的工程/产物名。 | `no_app` | — |
| `test_xcode_jobs_caps_low_memory_and_honors_override` | ≤12GB 并发减半；≥16GB 按核数；override 优先；非法 override 告警后忽略。 | `no_app` | — |

## 用例目录自身（`test_catalog.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_collect_titles_and_markers` | 收集 docstring 首行与 pytest 标记；parametrize 不算运行标记。 | `no_app` | — |
| `test_missing_intrusive_reason_fails_check` | 侵入用例没写理由：清单预检直接失败（理由可写在函数上或模块 pytestmark 上）。 | `no_app` | — |
| `test_render_groups_and_escapes` | 渲染按文件分组、转义表格竖线、缺说明显式标出。 | `no_app` | — |

## 磁盘清理与分支预算（`test_clean.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_cleanup_slug_removes_slug_artifacts_and_keeps_other_bundles` | cleanup_slug 清数据根/日志根/该 slug 的 CEF 克隆与 url_fetcher，不碰生产 App 克隆。 | `no_app` | — |
| `test_cleanup_slug_uses_system_tmpdir_when_worker_tmpdir_overridden` | worker TMPDIR 指向分支 tmp 时，CEF 克隆仍按 XHAN_UITEST_SYSTEM_TMPDIR 的真实 X 定位并清理。 | `no_app` | — |
| `test_slug_has_live_process_direct_and_fail_closed` | 活跃判定：精确匹配 slug 边界；pgrep 异常 fail-closed；非法 slug 抛错。 | `no_app` | — |
| `test_slug_has_live_process_real_pgrep_exact_slug` | 真进程命令行带 --test-instance <slug> 时命中；前缀相邻的别的 slug 不误命中。 | `no_app` | — |
| `test_system_temp_dir_ignores_tmp_override_and_uses_getconf` | override/TMPDIR 都是 /tmp 时不落成 /X，改走 getconf 解析真实用户临时根。 | `no_app` | — |
| `test_cleanup_slug_keeps_clone_while_instance_still_live` | 实例进程没退出时保留克隆/临时目录并告警；数据根/日志根仍按原逻辑清。 | `no_app` | — |
| `test_clean_keeps_shared_caches_locks_and_prunes_test_artifacts` | 默认 clean 保留共享缓存/locks、旧 dev 根与生产克隆，清旧 run/旧多份缓存/TMPDIR/克隆。 | `no_app` | — |
| `test_clean_all_removes_derived_data_and_cef_but_keeps_locks` | --all 额外清 DerivedData 与 CEF 缓存；仍保留共享 SourcePackages 与 daemon locks。 | `no_app` | — |
| `test_clean_skips_active_slug_clone_and_respects_runs_only` | 活跃实例的克隆跳过；--runs-only 只裁 run 与旧多份后端缓存。 | `no_app` | — |
| `test_clean_dry_run_lists_without_deleting` | clean --dry-run 只打印 [dry-run] 清单，不删克隆/残留。 | `no_app` | — |
| `test_workspace_budget_cleanup_order_and_dry_run` | 预算超限按 tmp→旧报告→后端缓存→DerivedData 清；dry-run 只报计划不删。 | `no_app` | — |
| `test_workspace_budget_resolution_and_report` | 预算优先级 env > uitest.local.json > uitest.json > 默认 4G；非法值报错。 | `no_app` | — |
| `test_workspace_latest_link_updates_atomically` | latest 软链指向最新报告目录，连续更新替换旧链接；真实目录不覆盖、告警。 | `no_app` | — |
| `test_run_uitest_pids_parses_and_handles_failures` | _run_uitest_pids：rc=0 解析数字、rc=1 空集、rc=2 返回 None、非数字 token 跳过并告警。 | `no_app` | — |
| `test_clean_skip_if_other_run_defers_prune` | 直接跑收尾：还有别的 run_uitest.sh 存活时跳过裁剪；只剩自己才裁旧报告。 | `no_app` | — |
| `test_clean_skip_if_other_run_excludes_locks_wrapper_ancestor` | 真实 locks.py 风格包装父进程（argv 含 run_uitest.sh）不会被差集误当其它实例。 | `no_app` | — |
| `test_ancestor_pids_failure_returns_none` | ps 失败或输出非数字：_ancestor_pids 返回 None 并告警（调用方据此保守跳过）。 | `no_app` | — |
| `test_clean_skip_if_other_run_conservative_on_ancestor_failure` | 祖先查询失败时保守跳过裁剪、保留旧报告并告警。 | `no_app` | — |
| `test_clean_skip_if_other_run_pgrep_error_is_conservative` | pgrep 查询失败时保守跳过裁剪并告警，不删任何报告。 | `no_app` | — |
| `test_enforce_cli_returns_3_when_still_over` | 预算清理完可再生项仍超时，workspace enforce CLI 退出 3 并给出提示。 | `no_app` | — |
| `test_disk_status_json_reports_worktree_budget` | uitestd status --disk --json 返回各 worktree 占用、预算与 breakdown。 | `no_app` | — |

## 契约基线（`test_contracts.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_health_without_auth` | 无 token 访问 /api/health 返回 200，状态 ready/starting。 | `no_app` | — |
| `test_api_requires_auth` | 业务接口不带 token 一律 401。 | `no_app` | — |
| `test_unknown_api_route_is_404` | 未知 /api 路由返回 404。 | `no_app` | — |
| `test_api_shape` | 列表接口的热点字段一个都不少（新增字段不拦）。 | `no_app` | — |

## test_conversations（`test_conversations.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_conversation_dropdown_switches` | 点顶栏会话胶囊选另一个会话；⌘⇧↑/↓ 也能切回且消息不串台。 | `intrusive` | popover 行点击必须 headed（否则关弹层） |
| `test_conversation_new_chat` | 从已有会话点 +：新空白 tab、tab 数 +1；空白态再点 + 复用空 tab 不叠加。 | — | — |
| `test_conversation_rename_refreshes` | API 改名 + 桥刷新后，下拉里显示新标题。 | — | — |
| `test_conversation_archive_on_hover` | hover 会话行出现归档键：点掉后行消失、API 列表也不再返回（真实指针，需前台）。 | `intrusive` | 真实 hover 才出现归档键 |
| `test_conversation_new_chat_shortcut` | ⌘N 从已有会话新建空白 tab（真实键盘，需前台）。 | `intrusive` | ⌘N 全局快捷键 |

## 并行门自身（`test_coordinator.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_base_slug_is_stable_and_valid` | 基准 app 的 slug 按 worktree 固定：源码不变时不再每次换 bundle id 重签。 | `no_app` | — |
| `test_split_by_file_keeps_files_whole_and_balances` | 按文件整组切分片：不拆模块、顺序不变、两边条数接近。 | `no_app` | — |
| `test_split_by_file_uses_history_weights` | 有历史耗时时按耗时配平：重的文件单独占一个 slot，不和轻文件挤在一起。 | `no_app` | — |
| `test_make_plan_covers_ship_and_regress` | ship 排 safe + intrusive + no_app_safe；regress 加 API journeys、no_app_all 与 meta，不重不漏。 | `no_app` | — |
| `test_make_plan_safe_routes_no_app_safe_to_api_worker` | safe 档把 no_app_safe 放 api worker，不占 App shard；meta 不跑。 | `no_app` | — |
| `test_make_plan_fast_covers_non_intrusive_non_slow` | fast 跑所有非侵入、非 slow 用例（含 no_app）；侵入与 slow 留给夜间/完整回归。 | `no_app` | — |
| `test_make_plan_deep_covers_intrusive_and_slow` | deep 把 fast 不跑的侵入与 slow 合成一个独占作业，重叠项只跑一次。 | `no_app` | — |
| `test_make_plan_intrusive_only` | intrusive 档只产一个独占作业，不切安全分片、不带 API。 | `no_app` | — |
| `test_make_plan_fast_rejects_missing_case` | fast 少排一条非侵入用例也必须报错，不能悄悄漏测。 | `no_app` | — |
| `test_make_target_plan_splits_ui_api_meta` | targeted 计划：优先级 meta > API_FILES > no_app > UI；no_app 走 api worker，不做全集覆盖断言。 | `no_app` | — |
| `test_collect_classes_keeps_no_app_out_of_regress_ui_and_api_wins_intersection` | no_app 不进 regress_ui；同时是 API_FILES 的节点只归 api，不重复进 no_app。 | `no_app` | — |
| `test_default_test_timeout_by_mode` | regress/deep/targeted/ship/intrusive 默认 300s；safe/fast 180s；显式 env 优先。 | `no_app` | — |
| `test_inventory_new_nodeids_and_only_validation` | --new 相对 main merge-base 的基线 suite.json 取新增；--only 校验当前收集集合。 | `no_app` | — |
| `test_targeted_arg_validation_rejects_bad_combo` | --new/--only/--base/--slots 只允许与 --targeted 正确搭配；plan-only 目标解析成功/失败分支。 | `no_app` | — |
| `test_targeted_main_manifest_and_env` | coordinator main targeted：plan.json 记录选中数与 select，worker env 带 XHAN_UITEST_TARGETED=1。 | `no_app` | — |
| `test_app_build_fingerprint_covers_app_inputs_only` | 指纹只跟 App 构建输入走：新增/修改源码与 CEF 版本会变，Tests 改动不影响。 | `no_app` | — |
| `test_run_build_reuses_cached_base_app` | 指纹命中跳过 xcodebuild 并复用基准 app；源码变/产物缺失/强制重建才真构建，失败清缓存。 | `no_app` | — |
| `test_reusable_base_app_rejects_bad_manifest_or_bundle` | 缓存/清单/plist 损坏或不匹配一律按不可复用，不抛异常。 | `no_app` | — |
| `test_make_plan_rejects_regress_collection_mismatch` | regress 的作业包必须等于 pytest 全量收集；不一致直接拒绝开跑。 | `no_app` | — |
| `test_case_nodeid_roundtrip_shape` | JUnit 的 classname + name 能还原成 pytest nodeid（重跑只喂失败项）。 | `no_app` | — |
| `test_merge_retry_keeps_first_failure_and_marks_flaky` | 重跑只作附注：首跑失败保留为主结果；重跑通过标 flaky，但仍算失败。 | `no_app` | — |
| `test_retry_cleans_slug_before_rerun` | 重跑前先收掉同 slug 的旧实例；重跑通过仍保持红（flaky 按失败算）。 | `no_app` | — |
| `test_junit_roundtrip_keeps_status_and_detail` | 合并后的 JUnit 必须能被 report.parse_junit 原样读回（状态 / 详情 / 跳过原因）。 | `no_app` | — |
| `test_junit_keeps_flaky_first_failure_and_retry` | flaky 在 JUnit 里仍是 failure；第一次详情保留，重跑结果走 system-out。 | `no_app` | — |
| `test_map_gate_rewrites_logs_relative_to_run_dir` | job 自己的 gate 日志改写成 run 级相对路径，且不修改原 dict。 | `no_app` | — |
| `test_pkill_cmd_marks_end_of_options` | slug 清理的 pattern 以 -- 开头，必须带 `--`，否则 pkill 当选项报错。 | `no_app` | — |
| `test_overall_rc_counts_rc1_without_failed_cases` | CEF/报告失败只有 rc=1、没有失败用例，门也必须红；环境失败归 3。 | `no_app` | — |
| `test_stop_terminates_process_group` | 异常兜底会终止整个 worker 进程组（连 pytest 子进程），不是只杀外壳。 | `no_app` | — |
| `test_cef_ok_uses_worker_failure_format` | worker 失败写的是 `FAIL: ...`（不含 cef_check）；最后一行不是 PASS 就必须红。 | `no_app` | — |
| `test_env_marks_sharded_only_for_regress_jobs` | 分片标记只给 regress 作业；worker TMPDIR 指向分支 tmp，原系统临时根保留给清理。 | `no_app` | — |
| `test_settings_precedence_and_retry_zero` | 配置覆盖顺序 CLI > 环境变量 > local > base；retry=0 合法（关闭重跑）。 | `no_app` | — |
| `test_settings_targeted_retry_default_and_override_order` | targeted 默认 retry=0；local/env/CLI 可显式覆盖，正式档位仍吃 uitest.json 的 1。 | `no_app` | — |
| `test_inventory_diff_report_is_bounded` | 清单 diff 最多列 40 条，余下只报总数（失败信息不刷屏）。 | `no_app` | — |
| `test_inventory_reads_collected_nodeids` | collect-only 输出只取 nodeid 行，忽略统计尾行与空行。 | `no_app` | — |
| `test_suite_problems_uses_bounded_diff` | suite_problems 的失败信息沿用 ≤40 条 diff，不整表打印。 | `no_app` | — |
| `test_adapter_rejects_bad_slug_before_touching_disk` | adapter 在碰磁盘前就拒绝非法 slug（防止写进奇怪的数据根）。 | `no_app` | — |
| `test_config_files_load_local_override` | uitest.local.json 覆盖 uitest.json；环境变量未设置时不受宿主影响。 | `no_app` | — |
| `test_parse_junit_marks_timeout` | pytest-timeout 的失败消息单独标 timeout；普通断言失败不能被误标。 | `no_app` | — |
| `test_pytest_timeout_contract` | 钉住 pytest-timeout 2.4.0 的失败消息：setup 与 call 都要能识别。 | `no_app` | — |
| `test_timeout_job_is_red_and_not_retried` | 作业超时是终态失败：不重跑、不清理重跑现场，门按红算。 | `no_app` | — |
| `test_env_resolves_real_system_tmpdir_when_tmpdir_missing` | base env 缺 TMPDIR（或 /tmp）时，不把 /tmp 当 X 根，改用 target 解析的真实临时根。 | `no_app` | — |
| `test_run_job_uses_worker_env_even_exclusive` | run_job（exclusive / 重跑路径）也必须走 _env：TMPDIR 指向分支 tmp，系统根保留。 | `no_app` | — |
| `test_run_job_timeout_kills_process_group` | 单作业路径超时：杀掉进程组，rc 记 1，并清理同 slug 残留。 | `no_app` | — |
| `test_run_pool_marks_hung_job_timeout` | 并行路径同样按 deadline 收掉卡住的作业，报告拿 rc=1 而不是永远等。 | `no_app` | — |
| `test_job_timeout_must_be_positive` | --job-timeout 0/负数会让作业一开跑就被杀；启动前直接拒绝。 | `no_app` | — |
| `test_timeout_case_is_not_retried` | pytest 级 timeout 与作业级一样不重跑：重跑只会再等一轮超时。 | `no_app` | — |
| `test_queue_job_skips_gate_and_manifest_helpers` | 队列子进程带 XHAN_UITEST_QUEUE_JOB 时不抢 gate；提前写 slugs.json/plan.json 原子落盘。 | `no_app` | — |
| `test_sigterm_handler_exits_143_for_cleanup` | SIGTERM 处理器让 coordinator 以 143 退出，finally 里的清理仍能执行。 | `no_app` | — |

## 深度探针（`test_deep_probe.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_deep_04_browser_history_and_reload` | 桥/CDP 点链接导航 → 后退/前进 → 重载；URL 与页面状态一起变。 | — | — |
| `test_deep_05_help_and_replay` | ⇧⌘/ 帮助：7 步轮播（箭头/方向键/跳步）→ 更多 7 项 → 重看浮层（自动前进/点外部退出/seen）。 | `intrusive` | ⇧⌘/ 帮助 + 方向键 |

## test_destructive（`test_destructive.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_document_delete_confirm` | 文档卡片菜单删除：取消保留；确认后列表消失并进回收站。 | `intrusive` | 右键菜单 + 确认框 |
| `test_artifact_delete_confirm` | 灵阅卡片菜单删除：取消保留；确认后列表与接口都消失。 | `intrusive` | 右键菜单 + 确认框 |
| `test_image_referenced_delete_confirm` | 被消息引用的图：删除前必须确认；取消保留，确认后消失。 | — | — |
| `test_book_delete_confirm` | 书架卡片菜单删除：取消保留原文件；确认后目录与卡片都消失。 | `intrusive` | 右键菜单 + 确认框 |

## 实例诊断（`test_doctor.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_parse_processes_skips_helpers_and_keeps_paths_with_spaces` | ps 解析：跳过 CEF Helper，路径含空格也能认出 App。 | `no_app` | — |
| `test_classify_bundles` | bundle id → prod / dev / uitest:<slug> / other。 | `no_app` | — |
| `test_entry_problem_only_flags_mismatch` | slug 与 --test-instance 对不上才算归属问题。 | `no_app` | — |
| `test_review_flags_duplicate_and_mismatch` | 同一 bundle 双开、slug 不一致都要报出来。 | `no_app` | — |
| `test_review_flags_override_residue_only_without_live_slug` | override 残留只在没有同 slug 实例时报警。 | `no_app` | — |
| `test_review_ignores_historical_instances_but_flags_wrong_owner` | 历史实例清单换 pid 不算问题，清单与 pid 身份不符才是。 | `no_app` | — |

## test_documents（`test_documents.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_document_modes_switch` | 列表 → 词云 → 回收站 → 列表：每档标题与内容都切换。 | `regress` | — |
| `test_document_audience_filter` | 成品 → 底稿 → 全部 → 成品：行集合随读者层级变化。 | `regress` | — |
| `test_document_search_filters_and_clears` | 按标题搜索只剩命中那篇；清空后同批其它文档回来；无结果断空态并清除恢复。 | `regress` | — |
| `test_document_trash_restore` | 回收站点「恢复」：回收站行消失，回列表后同一篇重新出现。 | `regress` | — |
| `test_document_pagination_loads_more` | 检索 30 篇后滚到底：第二页文档出现，第一页末尾仍在（追加不是替换）。 | `regress` | — |

## test_fake_llm（`test_fake_llm.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_intent_of_covers_api_journeys` | 8 条 API 旅程的提示词都能识别到对应意图。 | `no_app` | — |
| `test_stage_of_is_tool_then_text` | 0=还没有工具调用；2=工具已回填，该收尾。 | `no_app` | — |
| `test_bill_script_creates_directly_with_marker` | 记账脚本：主循环直接调 bookkeeping.create_bill，按 marker 造参数。 | `no_app` | — |
| `test_task_script_sends_worker_brief` | 文档/灵阅/检索都走 task.run，brief 只带真正的用户请求。 | `no_app` | — |
| `test_worker_document_script_reads_title_and_body` | worker 脚本：标题/正文从提示词「」里取，audience 固定 finished。 | `no_app` | — |
| `test_worker_both_creates_document_then_artifact` | 一次 worker 连做文档+灵阅：按已调用次数推进，最后收 worker_result。 | `no_app` | — |
| `test_worker_routing_only_for_group_tools` | 主循环带 task.run；worker 只有组工具，按工具集分流。 | `no_app` | — |
| `test_plan_script_uses_write_tool_so_gate_must_block_it` | plan 用例必须真的尝试写，才能证明服务端闸门拦住了。 | `no_app` | — |
| `test_final_stage_is_text_even_with_intent` | 第二阶段只回收尾文本，不再发工具调用。 | `no_app` | — |
| `test_unknown_marker_raises_instead_of_faking_success` | 缺 marker 直接报错，不能静默造一条假数据把旅程洗绿。 | `no_app` | — |

## test_fault_proxy（`test_fault_proxy.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_fault_proxy_passthrough_and_control` | 默认透传；注入 500 命中后恢复；DELETE 清规则；非法正则 400。 | `no_app` | — |
| `test_fault_proxy_delay_and_sse_streaming` | 延迟规则真的拖慢；SSE 首块先到、末块后到（代理没有整包缓冲）。 | `no_app` | — |

## test_fixtures（`test_fixtures.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_db_guard_rejects_non_uitest_paths` | 路径里没有 uitest / 文件名或父目录不对，都拒绝。 | `no_app` | — |
| `test_books_dir_rejects_non_uitest_slug` | 书架只写 xhanHelper-dev-uitest-*；prod/dev slug 直接拒绝。 | `no_app` | — |

## 分叉与回退（`test_fork_rewind.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_fork_rewind_message_menu` | 用户消息 hover 操作栏有复制/分叉/回退/调试按钮；非 user 无分叉/回退； | `intrusive` | hover 操作栏 + 确认框 |

## test_home（`test_home.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_home_greeting_and_cards` | 问候行 + 六张卡都在；首页行来自真实数据，最近条目最多 3 条。 | — | — |
| `test_home_card_opens_panel` | 点首页卡主体 → 对应面板 tab 成为 active（五个入口循环）。 | — | — |
| `test_home_recent_row_opens_detail` | 点首页最近条目 → 文档/灵阅打开对应 tab，图片打开灯箱（三类循环）。 | — | — |

## 图片库（`test_images.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_images_row_top_aligned` | 图片网格同行卡片顶边对齐：有描述/无描述混排仍齐（090 回归）。 | — | — |
| `test_image_lightbox_and_unreferenced_delete` | 点图 → 大图浮层 → 关闭回网格；未引用图点删除直接消失，接口也不再返回。 | — | — |
| `test_image_multi_select_delete` | 多选两张 → 批量删除 → 确认框 → 两张都消失。 | — | — |
| `test_image_pagination_loads_more` | 超过 50 张后滚到底：第一页之外的旧图出现（每页 50）。 | — | — |
| `test_images_source_filter` | 来源筛选：上传桶 / AI 生成桶互斥，切换后只显示对应来源（服务端过滤）。 | — | — |

## 输入栏（`test_input_bar.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_input_expanded_composer` | 全屏输入：打开、写草稿、收起后草稿留在普通输入框。 | — | — |
| `test_input_trust_confirm` | 完全信任：取消不改状态；确认后开启；再点一次直接关闭。 | — | — |
| `test_input_ephemeral_toggle` | 计划模式胶囊 plan/work；空白会话开无痕 → 待生效 → 再点取消。 | — | — |
| `test_input_attachments_tray` | 发送键跟随草稿/附件：空输入禁用→输入启用→清空禁用；桥注入两张草稿图后托盘出现、只发图也能发；清空后托盘消失、发送禁用。 | — | — |
| `test_input_enter_send_and_newline` | Shift+Enter 换行不发送；Enter 真正落一条 user 消息（真实键盘，需前台）。 | `intrusive` | Enter vs Shift+Enter（物理键盘） |
| `test_input_stop_generation` | 流式中点停止键：后端还在生成时 UI 能立刻停下（流式状态转 false）。 | `regress` | — |

## 聊天旅程（`test_journeys.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_journey_01_chat_stream_and_persist` | 聊天：输入 → 真实 SSE 流式 → 气泡回显 → 消息落库。 | — | — |
| `test_journey_03_image_gen_card` | 生图：UI → image_gen 工具 → 假方舟出图 → 卡片渲染 + 消息落库 + 私有原图鉴权。 | — | — |
| `test_journey_05_bill_and_memory_cards` | 账单/记忆卡片：真实写库 → 两张分栏卡 → 点账单开列表、点记忆弹详情。 | `regress` | — |
| `test_journey_06_card_size_uniform` | 卡片尺寸不随一轮出卡数量变化；收起态卡面打开记录、卡背展开全部。 | `regress`、`intrusive` | 卡片边缘/卡背物理命中区（mouse-click --headed） |
| `test_journey_08_push_all_card_types_and_reload` | push_card：同会话两轮（每轮两张）四类卡只读推送 → 字段正确、可点、记录不改；重载后四卡仍在。 | `regress` | — |
| `test_journey_09_push_worker_and_plan_mode` | push_card：task(content) 子任务出卡、plan 模式只读出卡且不写库。 | `regress` | — |
| `test_journey_10_push_card_guardrails` | push_card：普通查询不刷卡；推不存在的 id 工具失败、不出卡、不崩溃。 | `regress` | — |

## 布局几何（`test_layout.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_bug_033_window_min_width` | 窗口底线来自 WindowMinWidthStore，且必须落到 AppKit 的 contentMinSize。 | — | — |
| `test_bug_033_window_min_width_by_drag` | 拖窗口右边缘缩到最小：只对用户拖拽生效的 windowWillResize 也要守住底线。 | `intrusive`、`regress` | 窗口边框拖拽（windowWillResize） |
| `test_bug_014_pip_floor` | PiP 下窗口底线仍然成立，右栏卡片不能出窗。 | — | — |
| `test_bug_034_topbar_clears_card` | 034：功能按钮簇左缘落中栏卡片右缘右侧；424 档同时守住中栏/右栏几何不重叠。 | — | — |
| `test_bug_025_tab_switch_keeps_sidebar_width` | 025：切右栏功能（浏览器 ⇄ 文档）不能改宽度。 | — | — |
| `test_bug_032_composer_stack` | 032：计划便签在子任务面板上方，展开面板不压输入栏、不超封顶。 | — | — |
| `test_bug_085_tray_cells` | 085：上传态角标不能把格子撑宽，角标必须落在缩略图里。 | — | — |
| `test_bug_resize_seam_drag` | 右栏分隔线：拖 120pt，卡片宽反向变化 ≈120，且两张卡片不重叠。 | `intrusive`、`regress` | SwiftUI DragGesture 分隔线命中区 |
| `test_bug_resize_seam_drag_limits` | 右栏分隔线拖到极限：右拖停在 424，左拖停在上限且继续拖不再增长。 | `intrusive`、`regress` | SwiftUI DragGesture 分隔线命中区 |
| `test_layout_pip_roundtrip` | PiP 进出：进 PiP 右栏占满、中栏让位；退出后宽度/中栏/拖拽手柄都回来。 | — | — |

## 布局样例清单（`test_layout_manifest.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_layout_bug_samples` | 布局 bug 样例清单：automated 样例必须被收集，标记文档必须登记。 | `regress` | — |

## 用例清单（`test_manifest.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_suite_inventory` | 收集到的用例集合必须与 baseline/suite.json 完全一致。 | `no_app`、`regress` | — |
| `test_case_catalog_is_current` | 每条用例都有中文说明，CASES.md 与源码生成结果一致。 | `no_app` | — |
| `test_no_app_files_have_no_bridge_fixture` | 带 no_app 标记的用例（按 nodeid，不按模块）闭包不含 bridge/native/open_panel/open_home。 | `no_app` | — |
| `test_driver_layer_has_no_target_constants` | drivers/protocol 不出现 App 标识与固定路径（target 注入边界）。 | `no_app` | — |

## 原生 UI（`test_native_ui.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_native_02_close_tab_in_background` | 顶栏 5 个入口开 tab 后全部关闭回首页；后台点 tab × 关闭不抢前台、不动鼠标。 | — | — |
| `test_native_04_clear_data_alert` | 窄窗「更多」菜单打开并含打开文件/清除数据，关闭后前台不变；清除数据确认框文案正确、取消关闭后复原。 | `intrusive` | NSMenu 溢出菜单 + 确认框 |
| `test_native_05_open_file_panel` | 文件面板选本地 HTML：打开为兼容引擎 tab，前台复原。 | `intrusive`、`regress` | NSOpenPanel |
| `test_native_06_page_fullscreen` | 页面 HTML5 全屏：进原生全屏 Space，真实 Esc 退出并回原尺寸（087/088 回归）。 | `intrusive`、`regress` | 原生全屏 Space + CEF 消费 Esc |
| `test_native_07_prompt_history` | 输入框 ↑ 召回刚发出的那条；↓ 回到空草稿（键盘投递需要前台）。 | `intrusive` | ↑/↓ 召回历史 |
| `test_native_08_close_reopen` | 红 X 关窗后点 Dock 唤回主窗口（092）：有 CEF 停车窗也不丢，且不双开。 | `intrusive` | 关窗 + Dock 唤回 |
| `test_native_10_native_fullscreen_roundtrip` | 绿钮进原生全屏，菜单退出回原尺寸；全程有 CEF 停车窗（092 现场）。 | `intrusive`、`regress` | 绿钮 + 全屏 Space |

## test_nightly（`test_nightly.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_nightly_decide_modes` | 选档：无标记/源码变了走完整，fast 红则跳过，fast 绿只跑侵入。 | `no_app` | — |
| `test_nightly_newest_mtime_skips_generated_dirs` | 源码新鲜度只看源码：node_modules 等生成目录不参与。 | `no_app` | — |
| `test_nightly_fast_marker_roundtrip` | fast 标记写入后能读回 rc / commit / 报告路径。 | `no_app` | — |

## 构建残留（`test_override_state.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_begin_end_restores_user_file` | 用户手写文件：begin 备份、end 原样还原。 | `no_app` | — |
| `test_residue_from_killed_run_is_healed` | 被 SIGKILL 的上一轮（脚本文件 + 备份）→ 下一次运行仍还原用户文件。 | `no_app` | — |
| `test_managed_without_backup_is_removed` | 没有用户原文件时，end 直接删掉脚本文件。 | `no_app` | — |
| `test_stale_backup_restored_when_override_missing` | 备份在、override 不见了（被杀在还原中途）：下一次 end 仍还原用户文件。 | `no_app` | — |
| `test_live_slug_not_reported_as_residue` | 同 slug 实例还在跑时只提示备份，不误报残留。 | `no_app` | — |

## 实例归属（`test_ownership.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_pick_windows_keeps_only_instance_pid` | 同名 dev/prod App 同时在跑时，只留本实例 pid 的窗口。 | `no_app` | — |
| `test_windows_use_full_list_and_pid` | 窗口清单永远走全量 list-windows，再按 pid 收窄，不再传 --app。 | `no_app` | — |
| `test_main_window_prefers_area_over_width` | 1440×30 的菜单栏窗口比 1379×870 的主窗更宽，不能按宽度抢走 main。 | `no_app` | — |
| `test_main_windows_falls_back_to_offscreen` | 窗口在别的 Space（accessible=false）也要算主窗候选，交给 verify 拉回。 | `no_app` | — |
| `test_agent_rejects_name_targeting` | driver 层直接拦住按应用名定位/关闭，避免同名实例串台。 | `no_app` | — |
| `test_no_name_scoped_agent_calls` | drivers / 用例 / target 脚本里不允许再出现 agent-desktop 的 --app 参数。 | `no_app` | — |
| `test_matching_identity_has_no_errors` | pid / bundle / slug 全一致时不报错。 | `no_app` | — |
| `test_pid_mismatch_is_reported` | 桥的 pid 与实例清单不一致要报错。 | `no_app` | — |
| `test_bundle_and_slug_mismatch_are_reported` | bundle id / slug 与实例清单不一致要报错。 | `no_app` | — |
| `test_missing_pid_or_bridge_fields_is_reported` | 清单缺 pid、桥缺身份字段都不能当通过。 | `no_app` | — |

## test_panel_states（`test_panel_states.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_panel_error_retry` | 列表接口 500：显示错误 + 重试；清掉故障后点重试恢复真实数据。 | `regress` | — |
| `test_panel_loading` | 账单列表接口延迟 4s：先出 loading，再出数据（不是白屏）。 | `regress` | — |

## 右栏面板（`test_panels.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_panel_document_row_opens_reader` | 文档面板：点一行真的进阅读器（正文 AX 文本 + active tab）。 | `regress` | — |
| `test_panel_artifact_row_opens_reader` | 灵阅面板：点一条真的打开产物 tab（不是只渲染卡片）。 | `regress` | — |

## test_proactive（`test_proactive.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_server_tool_confirm_bar_renders_and_rejects` | 服务端 tool_confirm 确认条：展示标题与权限段，点拒绝后消失。 | `intrusive` | 物理点击服务端确认条；测试桥注入 tool_confirm |

## 桥协议（`test_protocol.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_health_accepts_current_version` | 当前协议版本通过校验，并原样返回 payload。 | `no_app` | — |
| `test_health_rejects_other_version` | 协议版本不一致或缺字段必须报 ProtocolError（不静默降级）。 | `no_app` | — |
| `test_capabilities_requires_commands` | capabilities 必须带非空 commands。 | `no_app` | — |

## 设备队列存储（`test_queue_store.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_schema_migrate_wal_and_high_version_guard` | 空库升到 user_version=1（WAL/busy_timeout/外键生效）；高于支持版本拒开。 | `no_app` | — |
| `test_migration_failure_rolls_back_and_keeps_backup` | 迁移失败单事务回滚、保留备份、版本不变；备份只留最近 3 份。 | `no_app` | — |
| `test_enqueue_fifo_dedupe_and_allow_duplicate` | FIFO 按 created_at,id；同 worktree+mode queued 去重，running 不去重，--allow-duplicate 强排。 | `no_app` | — |
| `test_concurrent_claim_only_one_wins` | 两条独立连接并发 claim 同一个 queued job，只成功一次。 | `no_app` | — |
| `test_cancel_queued_running_and_terminal_idempotent` | queued cancel 立即终态；running 写 cancel_requested（--force=2）；终态不可变且重复 cancel 幂等。 | `no_app` | — |
| `test_skipped_and_terminal_states_and_events` | queued auto skip 终态 rc=0；每次状态转换都有 job_event；终态不可再改。 | `no_app` | — |
| `test_preempt_requeues_and_fails_after_max_attempts` | 抢占 attempts+1 回队头（created_at 不变），到 3 次转 failed rc=3。 | `no_app` | — |
| `test_metrics_profiles_p90_recent_peak_and_preempted` | profile p90 取最近 10 条 completed；recent_peak 含 preempted；key 带 app 前缀与 worktree hash。 | `no_app` | — |
| `test_prune_jobs_logs_events_metrics_keeps_profiles_and_limit` | 终态只留最近 N 条并级联删事件/指标/日志；queued/running 与 profiles 不受影响。 | `no_app` | — |
| `test_daemon_events_retention_and_daemon_state_single_row` | daemon_state 单行覆盖更新；daemon_events 按保留条数裁剪。 | `no_app` | — |
| `test_cancel_unfinished_and_fail_queued_and_append_error` | purge --force 取消未完成；孤立 worktree 认领前 fail_queued rc=3；cleanup 错误追加不改终态。 | `no_app` | — |

## 资源保护与准入（`test_resource_guard.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_parse_samples_swapout_and_process_tree_rss` | 解析 memory_pressure/vm_stat/swapout 速率；进程树 + slug App RSS 求和，不含无关进程。 | `no_app` | — |
| `test_system_sampler_uses_lc_all_c_and_degrades_on_failure` | 采样子进程显式 LC_ALL=C；命令失败返回未知指标并打 warning。 | `no_app` | — |
| `test_validate_resource_guard_defaults_unknown_and_errors` | 缺 key 补默认、未知 key warning、非法范围/类型报错、mode_templates 补全。 | `no_app` | — |
| `test_level_yellow_red_sustained_extreme_and_hysteresis` | yellow → 单次低内存仍 yellow；连续 2 次才 red；极端单次立即 red；恢复需连续 3 次 green。 | `no_app` | — |
| `test_observe_build_phase_ignores_swapout_but_preempts_on_critical_mem` | 构建期 swapout 尖峰不算 red；只有 mem_free < 8% 极端内存不足才立即 red。 | `no_app` | — |
| `test_pressure_reason_reports_trigger_and_samples` | 抢占/准入原因写明触发阈值与当前 mem/swap/load；构建期只报告内存不足触发。 | `no_app` | — |
| `test_admit_green_yellow_slot_cap_and_memory_fit` | green 用请求 slots；yellow 封顶 1；内存不够逐级降 slot，仍不够不 claim 并给数字原因。 | `no_app` | — |
| `test_admit_profile_estimate_scaling_and_choice` | profile 选取 worktree≥3 → mode≥3；估算取 max(模板, 缩放 p90/recent, hint)。 | `no_app` | — |
| `test_admit_blocks_disk_load_block_and_red` | 磁盘 <15G、load/core≥1.5 持续 30s、red 档位都在认领前阻塞；拒绝原因明确。 | `no_app` | — |
| `test_admit_unknown_metrics_passes_with_flag` | 全部指标读不到：按 green 放行但 decision.unknown=True（daemon 写 load_unknown 事件）。 | `no_app` | — |
| `test_screen_is_locked_parses_ioreg_plist` | 屏幕锁定检查解析 IOConsoleUsers.CGSSessionScreenIsLocked。 | `no_app` | — |

## test_session（`test_session.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_panel_error_keeps_draft_and_retry` | 列表接口 500：面板显示错误态、聊天草稿不丢；清规则后重试恢复。 | `regress` | — |
| `test_private_image_not_exposed_by_public_url` | 私有图片：公开 URL 404，私有接口无 token 401、带 token 200。 | `regress`、`no_app` | — |

## test_settings（`test_settings.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_settings_appearance_persists` | 后台打开设置窗（加载/关闭不抢前台）→ 深色持久化；顶栏深浅色按钮切换往返；恢复跟随系统。 | — | — |
| `test_font_scale_shortcuts` | Cmd+= / Cmd+-：桥 font_scale 变、输入栏高度跟着变，回到原字号后高度复原。 | `intrusive` | ⌘=/⌘- 全局快捷键调字号 |
| `test_reflection_setting_toggle_persists` | 设置页「主动发现」开关：可见、可切换并即时持久化到服务端，关闭恢复默认。 | — | — |

## test_shell_authorization（`test_shell_authorization.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_command_authorization_sheet` | 「更多」→ 本地命令授权：空态 → 添加（真实键入路径/说明）→ 改文件失效 → 更新授权 → 移除 → 关闭。 | `intrusive` | 首页「更多」NSMenu + 系统文件输入（物理键入） |
| `test_shell_confirmation_bar` | 高危命令确认条：完整命令、可执行路径、workdir、未分析脚本提示、超时提示、允许/拒绝可用。 | `intrusive` | 物理点击确认条按钮；测试桥注入 client_tool_call 驱动确认条 |

## 状态基线（`test_state.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_normalize_tabs_are_stable_maps` | tab 列表归一化成按 id 的 map：顺序变化不算泄漏。 | `no_app` | — |
| `test_drop_ignored_removes_volatile_paths` | policy.ignore 能递归去掉 tab 的 URL/标题/加载态，保留内核与 agent。 | `no_app` | — |
| `test_diff_catches_nested_changes_and_ignores_noise` | 嵌套字段能定位；浮点噪声（≤0.5）不算变化。 | `no_app` | — |
| `test_classify_prefers_specific_policy` | 更具体的 allowed 覆盖通用的 must_restore；未知字段归 unclassified。 | `no_app` | — |
| `test_record_and_meta_roundtrip` | JSONL 只追加不覆盖；坏行跳过；meta 可读回。 | `no_app` | — |
| `test_report_reads_state_leaks` | 报告能读 run 根和 job 子目录的 state/leaks.jsonl，并跳过坏行。 | `no_app` | — |
| `test_restore_plan_clean_is_empty` | 状态没变就不发任何命令。 | `no_app` | — |
| `test_restore_plan_closes_extra_tabs` | 多出来的 panel / browser tab 由 close_all_tabs 一条收掉。 | `no_app` | — |
| `test_restore_plan_resizes_before_setting_width` | 窗口先还原、再设宽度：窄窗口下先设宽会被 clamp 反超。 | `no_app` | — |
| `test_restore_plan_temp_opens_for_width_when_closed` | 基线是关栏时，设宽度要临时开栏，最后再关回去并补一次窗口尺寸。 | `no_app` | — |
| `test_restore_plan_pip_first_engine_last` | PiP 先退（否则设宽会被填满覆盖）；引擎偏好最后重置。 | `no_app` | — |
| `test_residual_skips_derived_and_unresettable_fields` | 派生字段与「没有桥命令」的字段只报告；其余 must_restore 残留才算失败。 | `no_app` | — |
| `test_restore_drives_bridge_back_to_baseline` | 脏状态按计划执行后回到基线，派生字段靠重算收敛。 | `no_app` | — |
| `test_restore_skips_when_clean` | 干净用例不调任何写命令，也不轮询。 | `no_app` | — |
| `test_settle_rejects_window_drift_that_gate_flags` | 归位收敛不能把闸会报的 2pt 窗口漂移（1377→1379）当噪声放过。 | `no_app` | — |
| `test_restore_retries_window_after_late_overwrite` | 迟到的布局副作用覆盖窗口尺寸后，归位补一次 resize 并重新收敛。 | `no_app` | — |

## 原生面板（`test_surfaces.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_surface_books` | 书架面板打开：有书断卡片，无书断空态（不依赖用例执行顺序）。 | — | — |

## test_tab_refresh（`test_tab_refresh.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_document_tab_refreshes_after_inactive_edit` | 文档 tab 切走期间改库，切回原地刷新出新正文；轮末刷新不退化。 | `regress` | — |
| `test_document_tab_refreshes_after_remount` | 详情视图被最近 tab 淘汰后重挂（initial: true），激活回源仍刷新正文。 | `regress` | — |
| `test_artifact_tab_refreshes_after_inactive_edit` | 灵阅 tab 切走期间改库，切回原地刷新（spec identity 变化）；未改再切回走 304 不重建。 | `regress` | — |

## UI 契约（`test_ui_contracts.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_ax_inventory` | 主窗稳定 identifier 一个都不能少；新增不拦（增量不该让基线红）。 | — | — |

## 设备队列 CLI/daemon（`test_uitestd.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_env_clears_inherited_runtime_markers` | _env 必须清掉外层 job 注入的运行标记，只保留自己的测试配置。 | `no_app` | — |
| `test_cli_submit_validation_rejects_bad_manifest_and_options` | submit 校验 worktree/清单/runner/参数；daemon 未运行退出 2，旧 worktree 提示合并 main。 | `no_app` | — |
| `test_config_defaults_unknown_warning_invalid_and_file_load` | config.json 缺 key 补默认、未知 key warning、非法值报错；新建写完整默认且 0600。 | `no_app` | — |
| `test_daemon_env_whitelist_secret_rejection_and_path` | 环境白名单不复制调用者任意变量/密钥；daemon.env 拒绝密钥键与宽权限；PATH 合并基线。 | `no_app` | — |
| `test_preflight_tool_signing_aqua_screen_disk_and_state_dir` | 前置检查：缺工具/签名身份/非 Aqua/锁屏/磁盘不足/状态目录权限分别报错。 | `no_app` | — |
| `test_tcc_probe_checks_ax_screenshot_system_events` | TCC 探针执行 AX 读取/截图/System Events Esc 并汇总 ok/失败。 | `no_app` | — |
| `test_plist_content_and_daemon_install_refuses_running` | plist 内容完整且无密钥；daemon install 遇 running job 默认拒绝，--force 先 cancel 再安装。 | `no_app` | — |
| `test_uninstall_retains_data_and_purge_requires_force` | uninstall 默认保留 queue.db/plist 删除；--purge 非空队列拒绝，--force 取消清空并删 state。 | `no_app` | — |
| `test_wait_exit_codes_logs_report_and_status_errors` | wait 退出码 0/1/3/124；logs queued 提示；report 缺失/路径；不存在 id 退出 2。 | `no_app` | — |
| `test_daemon_happy_path_serial_fifo_metrics_cleanup_and_clean_stop` | daemon 串行跑两个 fake job（时间不重叠）；日志/报告/metrics/profile/清理/status 与干净退出。 | `no_app` | — |
| `test_dedupe_queued_cancel_and_allow_duplicate_cli` | 运行中 job 不参与去重；同 worktree+mode queued 去重返回原 id；cancel queued；--allow-duplicate 强排。 | `no_app` | — |
| `test_running_cancel_timeout_force_and_signal_kill` | 运行中 cancel/timeout/--force 杀死进程组并清理；子进程被信号杀 rc=128+sig + killed_by_signal。 | `no_app` | — |
| `test_daemon_restart_recovery_unclean_exit_queued_survives` | daemon 被 kill -9：下次启动写 unclean_exit、running 标 interrupted 并杀遗留进程、queued 继续跑。 | `no_app` | — |
| `test_tests_phase_started_markers` | 识别 worker 开跑标记（构建期结束）；构建/构建结果行不算。 | `no_app` | — |
| `test_build_phase_swapout_spike_does_not_preempt_until_tests` | 构建期 swapout 尖峰不抢占；worker 开跑后同样 swapout 才 red 并写明真实指标。 | `no_app` | — |
| `test_terminate_group_kills_setsid_descendant` | 子孙用 start_new_session 改了 pgid/session，terminate_group 也要按进程树清掉。 | `no_app` | — |
| `test_terminate_group_ps_failure_warns_once_and_falls_back` | ps 失败：每次终止只告警一次，并退回 _pgid_alive 探活。 | `no_app` | — |
| `test_process_tree_excludes_zombies_and_includes_detached_descendant` | 进程树跨 pgid/session 追 ppid 子孙；stat=Z 的僵尸不算存活。 | `no_app` | — |
| `test_read_log_tail_from_offset_ignores_old_and_large_segment` | 重试从 attempt 起点读；测试标记后超过 64KB 输出仍能识别（phase 扫描不截断）。 | `no_app` | — |
| `test_scheduling_claims_intrusive_screen_lock_and_resource_block` | 侵入不再等用户空闲；锁屏/资源 red 时不抢占、不越过队头。 | `no_app` | — |
| `test_stop_cancels_running_without_id_and_errors_when_idle` | uitestd stop：submit 提示中止命令；running 直接取消（JSON 形状/--force）；无 running rc=2。 | `no_app` | — |
| `test_missing_worktree_auto_nightly_and_load_unknown_inprocess` | 认领前校验 worktree 不存在→failed rc=3；auto skip 不占设备；auto 解析 mode；load_unknown 事件。 | `no_app` | — |
| `test_cleanup_hook_deletes_slots_calls_adapter_and_records_error` | 清理钩子删 run_dir/slots + 调 adapter.cleanup_slug；adapter 失败写 cleanup_error/error 不改终态。 | `no_app` | — |
| `test_timeout_priority_and_config_reload_keeps_old_on_error` | 超时优先级 --timeout > env > config > 默认；reload 成功更新，非法配置保留旧值并写事件。 | `no_app` | — |
| `test_daemon_reload_signal_and_status_json` | daemon reload 发 SIGHUP 热读配置（新旧配置事件）；daemon status --json 输出字段。 | `no_app` | — |
| `test_run_parallel_guard_blocks_direct_and_allows_plan_only` | daemon 活跃时直接跑设备门退出 2 并提示 submit；--plan-only/--doctor 放行。 | `no_app` | — |
| `test_run_uitest_direct_run_calls_workspace_enforce` | 直接跑（已过实例锁）走分支预算 enforce；不要把该钩子漏出测试假 python。 | `no_app` | — |
| `test_targeted_submit_daemon_argv_and_resources` | --new/--only 提交为 targeted 模式：1 slot、资源模板、daemon argv 透传选择参数。 | `no_app` | — |

## 窗口 chrome（`test_window_chrome.py`）

| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |
|---|---|---|---|
| `test_chrome_close_tab_shortcut` | ⌘⇧B 开合右侧栏并回原状态；⌘W 关闭右栏当前 tab（只关眼前这个，不影响别的）。 | `intrusive`、`regress` | 窗口 chrome 快捷键（⌘W / ⌘\） |
