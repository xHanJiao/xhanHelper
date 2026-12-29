import Foundation

extension Notification.Name {
    /// Bearer token 被服务端判为无效/过期/被淘汰。userInfo["token"] = 发起请求用的 token。
    static let authUnauthorized = Notification.Name("xhan.authUnauthorized")
}

class APIClient {
    let baseURL: String
    let token: String

    init(baseURL: String, token: String) {
        self.baseURL = baseURL
        self.token = token
    }

    /// 统一 401 出口：通知 DeviceManager 清会话（带上本次 token，旧快照不会误伤新登录），再抛错。
    private func unauthorizedError() -> NSError {
        NotificationCenter.default.post(name: .authUnauthorized, object: nil, userInfo: ["token": token])
        return NSError(domain: "APIClient", code: 401,
            userInfo: [NSLocalizedDescriptionKey: "unauthorized"])
    }

    // MARK: Conversations

    func listConversations(limit: Int = 50, offset: Int = 0, archived: Bool = false) async throws -> ConversationListResponse {
        var path = "/api/conversations?limit=\(limit)&offset=\(offset)"
        if archived { path += "&archived=true" }
        return try await get(path)
    }

    func getMessages(conversationId: String) async throws -> [Message] {
        return try await get("/api/conversations/\(conversationId)/messages")
    }

    func getMessagesCursor(conversationId: String, cursor: String = "", direction: String = "before", limit: Int = 7) async throws -> CursorMessages {
        var path = "/api/conversations/\(conversationId)/messages-v2?limit=\(limit)&direction=\(direction)"
        if !cursor.isEmpty { path += "&cursor=\(cursor)" }
        return try await get(path)
    }

    /// 批量查询会话内 user 消息的 LLM 消耗摘要（消息操作栏用）。
    func getMessageCosts(conversationId: String, messageIDs: [String]) async throws -> [String: MessageCostSummary] {
        guard let path = ForkRewindCore.messageCostsPath(conversationId: conversationId, messageIDs: messageIDs) else {
            return [:]
        }
        let res: MessageCostsResponse = try await get(path)
        return res.costs
    }

    func deleteMessage(conversationId: String, messageId: String) async throws {
        try await delete("/api/conversations/\(conversationId)/messages/\(messageId)")
    }

    func renameConversation(id: String, title: String) async throws {
        try await patch("/api/conversations/\(id)", body: ["title": title])
    }

    /// 置顶/取消置顶会话（复用 PATCH /api/conversations/:id 的 pinned 字段）。
    func setConversationPinned(id: String, pinned: Bool) async throws {
        try await patch("/api/conversations/\(id)", body: ["pinned": pinned])
    }

    /// 创建新会话（空白 tab 点击智能体绑定时用），agentID 可选绑定。
    func createConversation(agentID: String? = nil) async throws -> Conversation {
        var body: [String: Any] = [:]
        if let aid = agentID { body["agent_id"] = aid }
        return try await post("/api/conversations", body: body)
    }

    /// 切换会话绑定的智能体（复用 PATCH /api/conversations/:id 的 agent_id 字段），
    /// 返回服务端确认的 agent_id / agent_name。
    func setConversationAgent(id: String, agentID: String) async throws -> [String: String] {
        try await patch("/api/conversations/\(id)", body: ["agent_id": agentID])
    }

    /// 切换会话模式（"work" | "plan"）。模式只能由用户/客户端切换，LLM 无控制权。
    func updateConversationMode(id: String, mode: String) async throws {
        try await patch("/api/conversations/\(id)/mode", body: ["mode": mode])
    }

    /// 切换已有会话的无痕标记。服务端置 true 时会补挂 session_end 销毁任务；
    /// 默认会话禁止无痕（服务端 400）。
    func setConversationEphemeral(id: String, ephemeral: Bool) async throws {
        try await patch("/api/conversations/\(id)/ephemeral", body: ["ephemeral": ephemeral])
    }

    /// 获取当前会话的执行计划（todo，丑版展示用）
    func getConversationPlan(conversationId: String) async throws -> ConversationPlan {
        try await get("/api/conversations/\(conversationId)/plans")
    }

    /// 获取会话的上下文 token 用量与消耗金额（上下文圆环 + hover 浮层用）
    func getConversationUsage(conversationId: String) async throws -> ConversationUsage {
        try await get("/api/conversations/\(conversationId)/usage")
    }

    func deleteConversation(id: String) async throws {
        try await delete("/api/conversations/\(id)")
    }

    /// 恢复已归档会话。
    func restoreConversation(id: String) async throws {
        try await post("/api/conversations/\(id)/restore", body: [:])
    }

    /// 从某条用户消息分叉出新会话（完整可见历史复制，源会话不变）。返回新会话摘要。
    func forkConversation(conversationId: String, messageId: String, title: String? = nil) async throws -> Conversation {
        try await post(ForkRewindCore.forkPath(conversationId),
                       body: ForkRewindCore.forkBody(messageId: messageId, title: title), timeout: 150)
    }

    /// 回退当前会话到某条用户消息（隐藏其后消息；计划清空；不可撤销）。
    func rewindConversation(conversationId: String, messageId: String) async throws -> RewindResponse {
        try await post(ForkRewindCore.rewindPath(conversationId),
                       body: ForkRewindCore.rewindBody(messageId: messageId), timeout: 150)
    }

    /// 手动压缩会话上下文（同步等待摘要完成，服务端超时 120s）。返回 status=ok/nothing_to_compact。
    func compactConversation(id: String) async throws -> CompactConversationResponse {
        do {
            return try await post("/api/conversations/\(id)/compact", body: [:], timeout: 150)
        } catch let e as NSError {
            // 409/500 的 errMsg 在统一 JSON 包装里；拆出来给 toast 用
            if let data = e.localizedDescription.data(using: .utf8),
               let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
               let msg = obj["errMsg"] as? String, !msg.isEmpty {
                throw NSError(domain: e.domain, code: e.code, userInfo: [NSLocalizedDescriptionKey: msg])
            }
            throw e
        }
    }

    /// 显式终止运行中的 chat（ReAct 循环），返回是否找到运行中的会话
    func stopChat(conversationId: String) async throws -> Bool {
        struct StopResp: Decodable {
            let stopped: Bool
        }
        let resp: StopResp = try await post("/api/chat/stop", body: ["conversation_id": conversationId])
        return resp.stopped
    }

// MARK: Voice

    func getVoiceConfig() async throws -> VoiceConfigInfo {
        try await get("/api/voice/config")
    }

    /// 小贴士目录（服务端内嵌，客户端整份缓存；见 docs/design/tips-remote）。
    func getTips() async throws -> TipsCatalog {
        try await get("/api/tips")
    }

    /// 浏览器 WebSocket 不能带 Authorization，先换一次性 ticket。
    func createVoiceASRTicket() async throws -> VoiceTicketInfo {
        try await post("/api/voice/asr-ticket", body: [:])
    }

    /// 整段回复转 mp3；失败时服务端返回统一错误包装，这里只取原始音频。
    /// speaker 为空时不传，服务端用配置默认音色。
    func synthesizeSpeech(text: String, speaker: String = "") async throws -> Data {
        var body: [String: Any] = ["text": text]
        if !speaker.isEmpty { body["speaker"] = speaker }
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: "/api/voice/tts", method: "POST",
            body: try JSONSerialization.data(withJSONObject: body),
            headers: ["Content-Type": "application/json"], timeout: 120)
        let (data, resp) = try await APIRequest.send(req)
        let statusCode = resp.statusCode
        if statusCode == 401 {
            throw unauthorizedError()
        }
        guard statusCode == 200 else {
            let msg = APIRequest.apiErrorMessage(from: data, status: statusCode)
            throw NSError(domain: "APIClient", code: statusCode,
                userInfo: [NSLocalizedDescriptionKey: "语音合成失败（HTTP \(statusCode)）：\(msg.prefix(200))"])
        }
        return data
    }

    // MARK: LLM Config

    func getLLMConfig(agentId: String? = nil) async throws -> LlmConfig {
        var path = "/api/llm-config"
        if let aid = agentId { path += "?agent_id=\(aid)" }
        return try await get(path)
    }

    // MARK: Bills (P3 使用)

    func getBills(limit: Int = 50, offset: Int = 0, categorys: [String] = [], startDate: String = "", endDate: String = "", keyword: String = "", owner: String = "") async throws -> BillListResponse {
        let q = billFilterQuery(categorys: categorys, startDate: startDate, endDate: endDate, keyword: keyword, owner: owner)
        return try await get("/api/bills?limit=\(limit)&offset=\(offset)" + (q.isEmpty ? "" : "&" + q))
    }

    func fetchBillStats(categorys: [String] = [], startDate: String = "", endDate: String = "", keyword: String = "", owner: String = "") async throws -> BillStats {
        let q = billFilterQuery(categorys: categorys, startDate: startDate, endDate: endDate, keyword: keyword, owner: owner)
        return try await get("/api/bills/stats" + (q.isEmpty ? "" : "?" + q))
    }

    private func billFilterQuery(categorys: [String] = [], startDate: String = "", endDate: String = "", keyword: String = "", owner: String = "") -> String {
        var parts: [String] = []
        for category in categorys {
            parts.append("category=\(category.urlQueryEscaped)")
        }
        if !startDate.isEmpty { parts.append("start_date=\(startDate)") }
        if !endDate.isEmpty { parts.append("end_date=\(endDate)") }
        if !keyword.isEmpty { parts.append("keyword=\(keyword.urlQueryEscaped)") }
        if !owner.isEmpty { parts.append("owner=\(owner.urlQueryEscaped)") }
        return parts.joined(separator: "&")
    }

    func fetchBillOwners() async throws -> [String] {
        let resp: OwnersResponse = try await get("/api/bills/owners")
        return resp.owners
    }

    func fetchBillCategories() async throws -> [String] {
        let resp: CategoriesResponse = try await get("/api/bills/categories")
        return resp.category1List
    }

    func uploadBillsCSV(_ csvText: String) async throws -> ImportResult {
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: "/api/bills/import", method: "POST",
            body: csvText.data(using: .utf8), headers: ["Content-Type": "text/plain"])
        return try await doRequest(req)
    }

    func exportBillsCSV(startDate: String, endDate: String, categorys: [String] = [], keyword: String = "", owner: String = "") async throws -> String {
		let q = billFilterQuery(categorys: categorys, keyword: keyword, owner: owner)
		let path = "/api/bills/export?start_date=\(startDate)&end_date=\(endDate)" + (q.isEmpty ? "" : "&" + q)
		let req = try APIRequest.makeRequest(baseURL: baseURL, token: token, path: path)
		let (data, resp) = try await APIRequest.send(req)
		let statusCode = resp.statusCode
		if statusCode == 401 {
			throw unauthorizedError()
		}
		// 非 2xx 时服务端返回的是错误 JSON，不能当成 CSV 写盘（否则用户拿到一个内容是
		// {"status":"error"...} 的 bills.csv 还以为导出成功）。
		guard statusCode == 200 else {
			let msg = APIRequest.apiErrorMessage(from: data, status: statusCode)
			throw NSError(domain: "APIClient", code: statusCode,
				userInfo: [NSLocalizedDescriptionKey: "导出失败（HTTP \(statusCode)）：\(msg.prefix(200))"])
		}
		guard let csv = String(data: data, encoding: .utf8) else {
			throw NSError(domain: "APIClient", code: -1,
				userInfo: [NSLocalizedDescriptionKey: "导出内容不是 UTF-8 文本"])
		}
		return csv
	}

	// MARK: Notes

	// MARK: Documents

	/// tags 为多标签**交集**筛选（文档须同时含全部标签，空数组=不过滤）；keyword 非空时 fields 决定检索字段。
	/// audience 控制读者层级：nil=服务端默认 finished；"all"=不过滤；"internal"=只看材料。
	func listDocuments(tags: [String] = [], keyword: String? = nil, fields: Set<DocumentSearchField> = [], audience: String? = nil, limit: Int = 24, offset: Int = 0) async throws -> DocumentListResponse {
		var path = "/api/documents?limit=\(limit)&offset=\(offset)"
		if !tags.isEmpty {
			let joined = tags.joined(separator: ",")
			path += "&tags=\(joined.urlQueryEscaped)"
		}
		if let k = keyword, !k.isEmpty {
			path += "&keyword=\(k.urlQueryEscaped)"
			if !fields.isEmpty {
				path += "&fields=\(fields.map(\.rawValue).sorted().joined(separator: ","))"
			}
		}
		if let audience, !audience.isEmpty {
			path += "&audience=\(audience.urlQueryEscaped)"
		}
		return try await get(path)
	}

	/// 交集篇数：limit=0 让服务端只出 total，不拉列表。audience 与列表开关同口径。
	func documentCount(tags: [String], audience: String? = nil) async throws -> Int {
		let resp = try await listDocuments(tags: tags, audience: audience, limit: 0)
		return resp.total
	}

	func getDocument(id: String) async throws -> Document {
		return try await get("/api/documents/\(id)")
	}

	/// HTML 产物正文（唯一的正文出口；消息列表只带 id/title/summary）。
	/// staticVariant=true 时服务端返回无脚本静态变体并内联图片（下载 / PDF 用，隔离 V1 脚本）；
	/// inline=true 是旧参数（`?inline=1` 同样恒为静态变体，兼容旧调用）。
	func getArtifact(id: String, inline: Bool = false, staticVariant: Bool = false) async throws -> ArtifactPayload {
		var path = "/api/artifacts/\(id)"
		if staticVariant {
			path += "?static=1"
		} else if inline {
			path += "?inline=1"
		}
		return try await get(path)
	}

	/// 导入 Markdown（multipart file，单文件）。走统一 APIRequest（契约版本/平台/版本头齐全）。
	func importDocument(fileName: String, data: Data) async throws -> DocumentImportResponse {
		let req = try APIRequest.makeMultipartFileRequest(
			baseURL: baseURL, token: token, path: "/api/documents/import",
			fileName: fileName, fileData: data)
		return try await doRequest(req)
	}

	/// 导入 HTML 为灵阅页面（multipart file，单文件；服务端强制 Profile v1 normalizer）。
	func importArtifact(fileName: String, data: Data) async throws -> ArtifactImportResponse {
		let req = try APIRequest.makeMultipartFileRequest(
			baseURL: baseURL, token: token, path: "/api/artifacts/import",
			fileName: fileName, fileData: data)
		return try await doRequest(req)
	}

	/// 私有图字节（灵阅 `image:` scheme 用）。返回原始字节 + MIME，不解码。
	/// `fit=1` 走服务端 1600/q85 压缩副本（灵阅页只需要屏幕尺寸）；灯箱走原图。
	func imageBytes(id: String) async throws -> (Data, String) {
		let req = try APIRequest.makeRequest(baseURL: baseURL, token: token, path: "/api/images/\(id)/file?fit=1")
		let (data, resp) = try await APIRequest.send(req)
		switch resp.statusCode {
		case 200:
			return (data, resp.mimeType ?? "application/octet-stream")
		case 401:
			throw unauthorizedError()
		default:
			throw NSError(domain: "APIClient", code: resp.statusCode,
				userInfo: [NSLocalizedDescriptionKey: "读取图片失败"])
		}
	}

	/// 裸 HTML 正文（灵阅本地缓存用）。带 etag 时走 `If-None-Match`：
	/// 304 → `notModified=true`，调用方直接用本地缓存；200 → 新正文 + 新 etag。
	func fetchArtifactHTML(id: String, etag: String? = nil, cachedMeta: ArtifactHTMLMeta? = nil) async throws -> ArtifactHTMLResponse {
		var headers: [String: String] = [:]
		if let etag, !etag.isEmpty { headers["If-None-Match"] = etag }
		let req = try APIRequest.makeRequest(
			baseURL: baseURL, token: token, path: "/api/artifacts/\(id)/html", headers: headers)
		let (data, resp) = try await APIRequest.send(req)
		let meta = ArtifactHTMLMeta.forResponse(
			statusCode: resp.statusCode,
			policyVersion: resp.value(forHTTPHeaderField: "X-Artifact-Policy-Version"),
			effectiveJS: resp.value(forHTTPHeaderField: "X-Artifact-Effective-JS"),
			imageIDs: resp.value(forHTTPHeaderField: "X-Artifact-Image-IDs"),
			etag: resp.value(forHTTPHeaderField: "ETag") ?? etag,
			cached: cachedMeta)
		switch resp.statusCode {
		case 304:
			return ArtifactHTMLResponse(notModified: true, html: nil, etag: meta.etag ?? etag,
				policyVersion: meta.policyVersion, effectiveJS: meta.effectiveJS, imageIDs: meta.imageIDs)
		case 200:
			guard let html = String(data: data, encoding: .utf8) else {
				throw NSError(domain: "APIClient", code: 500,
					userInfo: [NSLocalizedDescriptionKey: "正文不是 UTF-8"])
			}
			return ArtifactHTMLResponse(notModified: false, html: html, etag: meta.etag,
				policyVersion: meta.policyVersion, effectiveJS: meta.effectiveJS, imageIDs: meta.imageIDs)
		case 401:
			throw unauthorizedError()
		default:
			let msg = APIRequest.apiErrorMessage(from: data, status: resp.statusCode)
			throw NSError(domain: "APIClient", code: resp.statusCode,
				userInfo: [NSLocalizedDescriptionKey: msg])
		}
	}

	/// 灵阅列表（右栏「灵阅」）：按时间倒序，不含正文。
	/// tags 为多标签**交集**筛选（空=不过滤）；keyword 搜标题/摘要；limit=0 时只出 total。
	func listArtifacts(tags: [String] = [], keyword: String? = nil, limit: Int = 30, offset: Int = 0) async throws -> ArtifactListResponse {
		var path = "/api/artifacts?limit=\(limit)&offset=\(offset)"
		if !tags.isEmpty {
			let joined = tags.joined(separator: ",")
			path += "&tags=\(joined.urlQueryEscaped)"
		}
		if let k = keyword, !k.isEmpty {
			path += "&keyword=\(k.urlQueryEscaped)"
		}
		return try await get(path)
	}

	/// 交集页数：limit=0 让服务端只出 total，不拉列表。
	func artifactCount(tags: [String]) async throws -> Int {
		let resp = try await listArtifacts(tags: tags, limit: 0)
		return resp.total
	}

	/// 灵阅标签词云：频次 + 共现边。
	func listArtifactTags() async throws -> ArtifactTagListResponse {
		return try await get("/api/artifacts/tags")
	}

	/// 删除一条产物（软删，无回收站；分享链接随之失效）。
	func deleteArtifact(id: String) async throws {
		try await delete("/api/artifacts/\(id)")
	}

	/// 批量删除（灵阅多选，软删，无回收站）。
	func deleteArtifacts(ids: [String]) async throws {
		try await post("/api/artifacts/batch-delete", body: ["ids": ids])
	}

	/// 生成或复用分享链接（幂等：重复调用返回同一个 token，不会作废已发出的链接）。
	func shareArtifact(id: String) async throws -> ArtifactShare {
		return try await post("/api/artifacts/\(id)/share", body: [:])
	}

	/// 撤销分享：旧链接立即 404。返回是否真的撤销了（本来没分享就是 false）。
	func unshareArtifact(id: String) async throws -> ArtifactUnshare {
		return try await deleteWithResponse("/api/artifacts/\(id)/share")
	}

	/// 词云标签统计。audience 与列表同口径：缺省 finished，all=不过滤。
	func listDocumentTags(audience: String? = nil) async throws -> DocumentTagListResponse {
		var path = "/api/documents/tags"
		if let audience, !audience.isEmpty {
			path += "?audience=\(audience.urlQueryEscaped)"
		}
		return try await get(path)
	}

    func deleteDocument(id: String) async throws {
        try await delete("/api/documents/\(id)")
    }

    /// 回收站列表（已软删的文档，按删除时间倒序）
    func listTrashDocuments(limit: Int = 24, offset: Int = 0) async throws -> DocumentListResponse {
        return try await get("/api/documents/trash?limit=\(limit)&offset=\(offset)")
    }

    /// 从回收站恢复
    func restoreDocument(id: String) async throws {
        try await post("/api/documents/\(id)/restore", body: [:])
    }

    /// 全部恢复回收站
    func restoreAllTrashDocuments() async throws {
        try await post("/api/documents/trash/restore", body: [:])
    }

    /// 清空回收站（永久删除）
    func purgeAllTrashDocuments() async throws {
        try await delete("/api/documents/trash")
    }

    // MARK: Annotations（文档划线批注）

    func listAnnotations(documentId: String, limit: Int = 200, offset: Int = 0) async throws -> DocumentAnnotationListResponse {
        return try await get("/api/documents/\(documentId)/annotations?limit=\(limit)&offset=\(offset)")
    }

    /// `quote` 是 DOM 选中文本，`prefix` / `suffix` 是选区前后的 DOM 纯文本（各 ≤60 字），
    /// 只在文中同一句出现多次时用于消歧 —— 服务端锚到第几处靠它。
    func createAnnotation(documentId: String, quote: String, note: String, prefix: String, suffix: String) async throws -> DocumentAnnotation {
        return try await post("/api/documents/\(documentId)/annotations",
                              body: ["quote": quote, "note": note, "prefix": prefix, "suffix": suffix])
    }

    func updateAnnotation(id: String, note: String) async throws -> AnnotationNoteUpdate {
        return try await patch("/api/annotations/\(id)", body: ["note": note])
    }

    func deleteAnnotation(id: String) async throws {
        try await delete("/api/annotations/\(id)")
    }

    /// 拉一条批注的完整讨论线程（按时间正序）。
    func listAnnotationReplies(annotationId: String, limit: Int = 100, offset: Int = 0) async throws -> AnnotationReplyListResponse {
        return try await get("/api/annotations/\(annotationId)/replies?limit=\(limit)&offset=\(offset)")
    }

    /// 让 AI 针对该批注回复；`content` 非空时先作为一条用户追问入线程再生成。
    /// 生成是同步长任务（服务端超时 120s），单独放宽请求超时到 130s，避免 60s 默认值先断。
    func replyToAnnotation(id: String, content: String?) async throws -> AnnotationReplyCreateResponse {
        var body: [String: Any] = [:]
        if let content, !content.isEmpty { body["content"] = content }
        return try await post("/api/annotations/\(id)/reply", body: body, timeout: 130)
    }

	// MARK: Memories (P3)

	func listMemories(limit: Int = 50, offset: Int = 0, source: String = "", topic: String = "") async throws -> MemoryListResponse {
		var path = "/api/memories?limit=\(limit)&offset=\(offset)"
		if !source.isEmpty { path += "&source=\(source)" }
		if !topic.isEmpty { path += "&topic=\(topic.urlQueryEscaped)" }
		return try await get(path)
	}

	/// 记忆词云：所有 topic 及出现次数（按次数倒序）
	func listMemoryTopics() async throws -> MemoryTopicListResponse {
		return try await get("/api/memories/topics")
	}

	func deleteMemory(id: String) async throws {
		try await delete("/api/memories/\(id)")
	}

	func batchGetMemories(ids: [String]) async throws -> [UserMemory] {
		return try await post("/api/memories/batch", body: ["ids": ids])
	}

	func batchDeleteMemories(ids: [String]) async throws {
		let _: [String: Int] = try await post("/api/memories/batch-delete", body: ["ids": ids])
	}

	/// 用户反馈：0 未评 / 1 有用 / -1 没用
	func setMemoryRating(id: String, rating: Int) async throws {
		try await patch("/api/memories/\(id)/rating", body: ["rating": rating])
	}

	// MARK: 用户画像（设置页「关于我」）

	/// 拉取画像：按层分组，全部白名单字段都会返回（空字段 items 为 []）。
	func getProfile() async throws -> ProfileResponse {
		return try await get("/api/profile")
	}

	/// 用户手动新增一条画像事实（服务端标 source=user，模型不得覆盖）。
	func createProfileFact(field: String, value: String) async throws -> ProfileFactItem {
		return try await post("/api/profile/facts", body: ["field": field, "value": value])
	}

	/// 用户改一条画像事实（改后归用户所有，模型不得覆盖）。
	func updateProfileFact(id: String, value: String) async throws {
		try await patch("/api/profile/facts/\(id)", body: ["value": value])
	}

	/// 用户删一条画像事实（服务端置 rejected，模型永不写回）。
	func deleteProfileFact(id: String) async throws {
		try await delete("/api/profile/facts/\(id)")
	}

	// MARK: Agents (P3)
	func listAgents(limit: Int = 50) async throws -> AgentListResponse {
		return try await get("/api/agents?limit=\(limit)")
	}

	/// 输入栏智能体选择器列表：首位为当前会话激活智能体（active=true），
	/// 其余按创建时间倒序分页（cursor 为 offset，每页 10 条）。
	func listAgentsForInputBar(convID: String?, cursor: Int = 0) async throws -> InputBarAgentListResponse {
		var path = "/api/agents-for-input-bar?cursor=\(cursor)"
		if let cid = convID, !cid.isEmpty { path += "&conv_id=\(cid)" }
		return try await get(path)
	}

	func createAgent(name: String, systemPrompt: String, model: String? = nil, thinking: Bool? = nil, temperature: Double? = nil, maxTokens: Int? = nil) async throws -> Agent {
		var cb: [String: Any] = ["name": name, "system_prompt": systemPrompt]
        if let m = model { cb["model"] = m }
        var p: [String: Any] = [:]
        if let t = thinking { p["thinking"] = t }
        if let temp = temperature { p["temperature"] = temp }
        if let mt = maxTokens { p["max_tokens"] = mt }
        if !p.isEmpty, let jsonData = try? JSONSerialization.data(withJSONObject: p),
           let jsonStr = String(data: jsonData, encoding: .utf8) {
            cb["params_json"] = jsonStr
        } else if !p.isEmpty {
            LogBuffer.shared.error("APIClient.createAgent: failed to serialize params_json")
        }
        return try await post("/api/agents", body: cb)
	}

	func updateAgent(id: String, name: String? = nil, systemPrompt: String? = nil, model: String? = nil, thinking: Bool? = nil, temperature: Double? = nil, maxTokens: Int? = nil) async throws -> Agent {
		var body: [String: Any] = [:]
		if let n = name { body["name"] = n }
		if let s = systemPrompt { body["system_prompt"] = s }
		if let m = model { body["model"] = m }
		var p: [String: Any] = [:]
		if let t = thinking { p["thinking"] = t }
		if let temp = temperature { p["temperature"] = temp }
		if let mt = maxTokens { p["max_tokens"] = mt }
        if !p.isEmpty, let jsonData = try? JSONSerialization.data(withJSONObject: p),
           let jsonStr = String(data: jsonData, encoding: .utf8) {
            body["params_json"] = jsonStr
        } else if !p.isEmpty {
            LogBuffer.shared.error("APIClient.updateAgent: failed to serialize params_json")
        }
		return try await patch("/api/agents/\(id)", body: body)
	}

	func deleteAgent(id: String) async throws {
		try await delete("/api/agents/\(id)")
	}

	// MARK: Prompts

	// MARK: Client Tools（本地 MCP 工具结果回传）

	// resultJSON: MCP tools/call 的 result 原始 JSON（对象）。
	// 服务端按 json.RawMessage 绑定，这里以原生 JSON 值上送，避免双重编码。
	func submitToolResult(callId: String, resultJSON: Data?, error: String? = nil) async throws {
		var body: [String: Any] = ["call_id": callId]
		if let d = resultJSON, !d.isEmpty {
			if let obj = try? JSONSerialization.jsonObject(with: d) {
				body["result"] = obj
			} else {
				body["result"] = String(data: d, encoding: .utf8) ?? ""
			}
		}
		if let e = error { body["error"] = e }
		let _: [String: String] = try await post("/api/chat/tool-result", body: body)
	}

    // MARK: Proactive（主动任务）

    /// 待查看投递（服务端只返回 pending 且未过期；App 重启后仍 pending 的会再次提示）。
    func proactivePendingDeliveries() async throws -> [ProactiveDeliveryItem] {
        let res: ProactivePendingDeliveriesResponse = try await get("/api/proactive/pending-deliveries")
        return res.items
    }

    /// 客户端能力声明（与旧客户端隔离 reflection run）。
    static let proactiveClientCapabilitiesHeader = "X-Client-Capabilities"
    static let proactiveReflectionCapability = "reflection_v1"

    /// 客户端轮询待执行的客户能力 run（无则 nil；携带 reflection capability）。
    func proactivePendingRun() async throws -> ProactivePendingRunInfo? {
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: "/api/proactive/pending-run",
            headers: [APIClient.proactiveClientCapabilitiesHeader: APIClient.proactiveReflectionCapability])
        let res: ProactivePendingRunResponse = try await doRequest(req)
        return res.run
    }

    /// 主动发现设置与阈值（GET /api/proactive/reflection）。
    func proactiveGetReflection() async throws -> ProactiveReflectionConfig {
        try await get("/api/proactive/reflection")
    }

    /// 主动发现开关（PUT /api/proactive/reflection）。
    func proactiveSetReflection(enabled: Bool) async throws -> ProactiveReflectionConfig {
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: "/api/proactive/reflection", method: "PUT",
            body: try JSONSerialization.data(withJSONObject: ["enabled": enabled]),
            headers: ["Content-Type": "application/json"])
        return try await doRequest(req)
    }

    /// 上报本地连续活跃达到阈值（POST /api/proactive/reflection/eligible，body 空对象）。
    func proactiveReflectionEligible() async throws -> ProactiveReflectionEligibleResponse {
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: "/api/proactive/reflection/eligible", method: "POST",
            body: Data("{}".utf8), headers: ["Content-Type": "application/json"])
        return try await doRequest(req)
    }

    /// 打开投递（懒创建会话；幂等，同一批返回同一 conversation_id）。
    func openProactiveDeliveries(ids: [String]) async throws -> String {
        let res: ProactiveOpenResponse = try await post("/api/proactive/deliveries/open", body: ["delivery_ids": ids])
        return res.conversationID
    }

    /// 手动关闭待查看卡片：服务端把本人 pending 投递置 dismissed（幂等）。
    func proactiveDismissDeliveries(ids: [String]) async throws {
        try await post("/api/proactive/deliveries/dismiss", body: ["delivery_ids": ids])
    }

    /// 回执服务端工具调用前确认条（同意/拒绝）。
    func submitToolConfirm(confirmID: String, approved: Bool) async throws {
        try await post("/api/chat/tool-confirm", body: ["confirm_id": confirmID, "approved": approved])
    }

    // MARK: Auth

    /// 续期并返回服务端下发的 is_admin（旧服务端无该字段时返回 nil）。
    func refreshToken() async throws -> Bool? {
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: "/api/auth/refresh", method: "POST")
        let res: RefreshTokenResult = try await doRequest(req)
        return res.isAdmin
    }

    // MARK: Share

    func getDocumentShare(docID: String) async throws -> DocumentShareResult {
        return try await get("/api/documents/\(docID)/share")
    }

    func createDocumentShare(docID: String) async throws -> DocumentShareResult {
        return try await post("/api/documents/\(docID)/share", body: [:])
    }

	// MARK: Internal

    /// 上传一张图片到图床，返回服务端分配的 image_id（发送时作为 attachments 传回）。
    func uploadImage(_ data: Data, filename: String) async throws -> UploadedImage {
        let boundary = "----xhanBoundary\(UUID().uuidString)"
        var body = Data()
        body.append("--\(boundary)\r\n".data(using: .utf8)!)
        body.append("Content-Disposition: form-data; name=\"file\"; filename=\"\(filename)\"\r\n".data(using: .utf8)!)
        body.append("Content-Type: application/octet-stream\r\n\r\n".data(using: .utf8)!)
        body.append(data)
        body.append("\r\n--\(boundary)--\r\n".data(using: .utf8)!)

        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: "/api/images/upload", method: "POST",
            body: body, headers: ["Content-Type": "multipart/form-data; boundary=\(boundary)"])
        return try await doRequest(req)
    }

    /// 拉取私有图字节（需 Bearer 鉴权；私有图不能走 AsyncImage）。
    /// `fit=true` 走服务端 1600/q85 压缩副本（缩略图够用，别为一张 20pt 小图拉原图）。
    /// fit=1 → 1600px（灵阅/灯箱）；thumb=1 → 320px（图片库网格）。
    /// 两者同时带时服务端 thumb 优先；老后端不认识 thumb，会按 fit=1 返回 1600。
    func fetchImageData(id: String, fit: Bool = false, thumb: Bool = false) async throws -> Data {
        var path = "/api/images/\(id)/file"
        var query: [String] = []
        if fit { query.append("fit=1") }
        if thumb { query.append("thumb=1") }
        if !query.isEmpty { path += "?" + query.joined(separator: "&") }
        let req = try APIRequest.makeRequest(baseURL: baseURL, token: token, path: path)
        let (data, resp) = try await APIRequest.send(req)
        let statusCode = resp.statusCode
        if statusCode == 401 {
            throw unauthorizedError()
        }
        guard statusCode == 200 else {
            let msg = APIRequest.apiErrorMessage(from: data, status: statusCode)
            throw NSError(domain: "APIClient", code: statusCode,
                userInfo: [NSLocalizedDescriptionKey: "load image failed (status \(statusCode)): \(msg.prefix(200))"])
        }
        return data
    }

    /// 图片库列表（管理页）：本人全部图，服务端按 created_at 倒序
    func listImages(limit: Int = 50, offset: Int = 0, source: String? = nil) async throws -> ImageListResponse {
        var path = "/api/images?limit=\(limit)&offset=\(offset)"
        if let source { path += "&source=\(source)" }
        return try await get(path)
    }

    /// 删除一张图（服务端删记录 + 文件；已被消息引用的图删后对话里会显示占位）。
    /// 被灵阅页面/文档 pin 住的图服务端会回 409：翻成一句人话，别把 JSON 直接弹给用户。
    func deleteImage(id: String) async throws {
        do {
            try await delete("/api/images/\(id)")
        } catch let error as NSError where error.code == 409 {
            throw NSError(domain: "APIClient", code: 409, userInfo: [
                NSLocalizedDescriptionKey: "这张图正被灵阅页面或文档使用，先删页面/文档或换图再删",
            ])
        }
    }

    /// Flash 确认条分析：POST /api/shell/explain（超时 5s；失败/超时由调用方隐藏 AI 区块）。
    func shellExplain(_ request: ShellExplainRequest) async throws -> ShellExplainResult {
        try await post("/api/shell/explain", body: request.jsonObject, timeout: 5)
    }

    // MARK: Local Backup（本地模式）

    /// 立即触发一次本地数据备份。服务端同步执行（当前体积约 20s）。
    func triggerLocalBackup() async throws -> LocalBackupArchive {
        let resp: LocalBackupTriggerResponse = try await post("/api/local/backup", body: [:])
        return resp.archive
    }

    private func get<T: Decodable>(_ path: String) async throws -> T {
        let req = try APIRequest.makeRequest(baseURL: baseURL, token: token, path: path)
        return try await doRequest(req)
    }

    private func patch(_ path: String, body: [String: Any]) async throws {
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: path, method: "PATCH",
            body: try JSONSerialization.data(withJSONObject: body),
            headers: ["Content-Type": "application/json"])
        try await doRequestStatusOnly(req)
    }

    private func post<T: Decodable>(_ path: String, body: [String: Any], timeout: TimeInterval? = nil) async throws -> T {
        // timeout 覆盖默认 60s 请求超时（长任务：批注生成服务端预算 120s）
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: path, method: "POST",
            body: try JSONSerialization.data(withJSONObject: body),
            headers: ["Content-Type": "application/json"], timeout: timeout)
        return try await doRequest(req)
    }

    /// POST 但只校验统一包装，不解析 data 结构。
    private func post(_ path: String, body: [String: Any]) async throws {
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: path, method: "POST",
            body: try JSONSerialization.data(withJSONObject: body),
            headers: ["Content-Type": "application/json"])
        try await doRequestStatusOnly(req)
    }

    private func patch<T: Decodable>(_ path: String, body: [String: Any]) async throws -> T {
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: path, method: "PATCH",
            body: try JSONSerialization.data(withJSONObject: body),
            headers: ["Content-Type": "application/json"])
        return try await doRequest(req)
    }

    private func delete(_ path: String) async throws {
        let req = try APIRequest.makeRequest(baseURL: baseURL, token: token, path: path, method: "DELETE")
        try await doRequestStatusOnly(req)
    }

    /// DELETE 但要把 `data` 解析出来（撤销分享要知道是否真的撤销了）。
    private func deleteWithResponse<T: Decodable>(_ path: String) async throws -> T {
        let req = try APIRequest.makeRequest(baseURL: baseURL, token: token, path: path, method: "DELETE")
        return try await doRequest(req)
    }

    /// 只校验统一包装（HTTP 200 + status=="ok"），不解析 data 具体结构。
    /// 用于 DELETE 等 data 结构不确定、仅需确认成功的接口。
    private func doRequestStatusOnly(_ req: URLRequest) async throws {
        let (data, resp) = try await APIRequest.send(req)
        let statusCode = resp.statusCode
        if statusCode == 401 {
            throw unauthorizedError()
        }
        guard statusCode == 200 else {
            let msg = APIRequest.apiErrorMessage(from: data, status: statusCode)
            throw NSError(domain: "APIClient", code: statusCode,
                userInfo: [NSLocalizedDescriptionKey: msg])
        }
        let wrapper = try JSONDecoder().decode(APIResponse<EmptyData>.self, from: data)
        guard wrapper.status == "ok" && wrapper.errorCode == 0 else {
            let msg = wrapper.errMsg.isEmpty ? "unknown error (code: \(wrapper.errorCode))" : wrapper.errMsg
            throw NSError(domain: "APIClient", code: wrapper.errorCode,
                userInfo: [NSLocalizedDescriptionKey: msg])
        }
    }

    @discardableResult
    private func doRequest<T: Decodable>(_ req: URLRequest) async throws -> T {
        let (data, resp) = try await APIRequest.send(req)
        let statusCode = resp.statusCode
        if statusCode == 401 {
            throw unauthorizedError()
        }
        guard statusCode == 200 else {
            let msg = APIRequest.apiErrorMessage(from: data, status: statusCode)
            throw NSError(domain: "APIClient", code: statusCode,
                userInfo: [NSLocalizedDescriptionKey: msg])
        }
        let wrapper = try JSONDecoder().decode(APIResponse<T>.self, from: data)
        if wrapper.status == "error" || wrapper.errorCode != 0 {
            let msg = wrapper.errMsg.isEmpty ? "unknown error (code: \(wrapper.errorCode))" : wrapper.errMsg
            throw NSError(domain: "APIClient", code: wrapper.errorCode,
                userInfo: [NSLocalizedDescriptionKey: msg])
        }
        guard let value = wrapper.data else {
            throw NSError(domain: "APIClient", code: 500,
                userInfo: [NSLocalizedDescriptionKey: "empty response data"])
        }
        return value
    }

}

private struct APIResponse<T: Decodable>: Decodable {
    let status: String
    let errorCode: Int
    let errMsg: String
    let data: T?
}

struct CompactConversationResponse: Decodable {
    let status: String
    let compaction: CompactionInfo?

    struct CompactionInfo: Decodable {
        // tokens 等字段设为可选：兼容旧后端可能缺字段的响应，避免整份响应解码失败。
        let id: String?
        let tokensBefore: Int?
        let tokensAfter: Int?
        let createdAt: String?

        enum CodingKeys: String, CodingKey {
            case id
            case tokensBefore = "tokens_before"
            case tokensAfter = "tokens_after"
            case createdAt = "created_at"
        }
    }
}

// MARK: Voice

struct VoiceConfigInfo: Codable {
    let enabled: Bool
    let ready: Bool
    let speaker: String
    let language: String
    let maxSeconds: Int
    /// C 模式单次会话上限（秒）；空闲收口由客户端判定。
    /// 可选：灰度/回滚时连旧后端没有这个字段，不能让整份配置解码失败。
    let sessionSeconds: Int?
    /// 可选同理：旧后端没有音色列表。
    let speakers: [VoiceSpeaker]?

    enum CodingKeys: String, CodingKey {
        case enabled, ready, speaker, language, speakers
        case maxSeconds = "max_seconds"
        case sessionSeconds = "session_seconds"
    }
}

struct VoiceSpeaker: Codable, Identifiable {
    let id: String
    let name: String
}

struct VoiceTicketInfo: Codable {
    let ticket: String
    let expiresIn: Int

    enum CodingKeys: String, CodingKey {
        case ticket
        case expiresIn = "expires_in"
    }
}

/// 用于只关心包装层校验、忽略 data 具体结构的请求
private struct EmptyData: Decodable {}

// MARK: Local Backup

struct LocalBackupArchive: Codable {
    let name: String
    let path: String
    let bytes: Int64
    let createdAt: String?

    enum CodingKeys: String, CodingKey {
        case name, path, bytes
        case createdAt = "created_at"
    }
}

private struct LocalBackupTriggerResponse: Codable {
    let archive: LocalBackupArchive
}

// MARK: List Response models

struct ConversationListResponse: Codable {
    let conversations: [Conversation]
    let total: Int
}

struct BillListResponse: Codable {
    let bills: [Bill]
    let total: Int
}

struct BillStats: Codable {
    let count: Int
    let sum: Double
}

struct OwnersResponse: Codable {
    let owners: [String]
}

struct CategoriesResponse: Codable {
    let category1List: [String]

    enum CodingKeys: String, CodingKey {
        case category1List = "category1_list"
    }
}

struct MemoryListResponse: Codable {
    let memories: [UserMemory]
    let total: Int
}

/// 记忆主题词云用的 topic 及出现次数。
struct MemoryTopic: Identifiable, Codable, Equatable {
    let topic: String
    let count: Int

    var id: String { topic }
    var cloudTag: CloudTag { CloudTag(name: topic, count: count) }
}

struct MemoryTopicListResponse: Codable {
    let topics: [MemoryTopic]
}

struct AgentListResponse: Codable {
    let agents: [Agent]
    let total: Int
}

/// 输入栏智能体选择器条目：服务端 InputBarAgentDTO（Agent 全字段 + active）。
struct InputBarAgent: Identifiable, Codable {
    let id: String
    let userId: String
    let name: String
    let systemPrompt: String
    let summary: String?
    let model: String
    let paramsJson: String?
    let createdAt: String
    let active: Bool

    enum CodingKeys: String, CodingKey {
        case id
        case userId = "user_id"
        case name
        case systemPrompt = "system_prompt"
        case summary, model
        case paramsJson = "params_json"
        case createdAt = "created_at"
        case active
    }
}

struct InputBarAgentListResponse: Decodable {
    let agents: [InputBarAgent]
    /// 服务端分页大小（cursor 按此步进；旧服务端未下发时默认 10）
    let pageSize: Int

    enum CodingKeys: String, CodingKey {
        case agents
        case pageSize = "page_size"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        agents = try c.decode([InputBarAgent].self, forKey: .agents)
        pageSize = try c.decodeIfPresent(Int.self, forKey: .pageSize) ?? 10
    }
}

struct LlmConfig: Codable {
    let temperature: Double?
    let maxTokens: Int?
    let thinking: Bool?

    enum CodingKeys: String, CodingKey {
        case temperature, thinking
        case maxTokens = "max_tokens"
    }
}

// MARK: Bill model (P3)

struct Bill: Identifiable, Codable {
    let id: String
    let item: String
    let amount: Double
    let category1: String
    let category2: String
    let consumeType: String?
    let payType: String?
    let owner: String?
    let remark: String?
    let date: String
    let status: Int

    enum CodingKeys: String, CodingKey {
        case id, item, amount, category1, category2
        case consumeType = "consume_type"
        case payType = "pay_type"
        case owner, remark, date, status
    }
}

struct ImportResult: Codable {
    let imported: Int
    let skipped: Int
    let total: Int
    let errors: [String]?
}

// MARK: Memory model

struct UserMemory: Identifiable, Codable, Equatable {
    let id: String
    let userId: String
    let memoryValue: String
    let topic: String?
    let tags: String?
    let facts: String?
    let source: String
    let confirmCount: Int?
    /// 用户反馈：0 未评 / 1 有用 / -1 没用（可变，供客户端乐观更新）
    var rating: Int?
    let createdAt: String

    /// 细节列表（服务端下发的 JSON 数组字符串；非 JSON 遗留数据返回 nil）
    var factsList: [String]? {
        guard let json = facts, let data = json.data(using: .utf8) else { return nil }
        return try? JSONDecoder().decode([String].self, from: data)
    }

    enum CodingKeys: String, CodingKey {
        case id
        case userId = "user_id"
        case memoryValue = "memory_value"
        case topic, tags, facts, source
        case confirmCount = "confirm_count"
        case rating
        case createdAt = "created_at"
    }
}

// MARK: Agent model

struct Document: Identifiable, Codable, Equatable {
    let id: String
    let userId: String
    let title: String
    let content: String
    let tags: String?
    /// 读者层级：finished=给用户读；internal=给助手后续工作用（默认不呈现）。
    /// 用可选：客户端先于服务端更新时不至于整列表解码失败。
    let audience: String?
    let conversationId: String?
    let createdAt: String
    let updatedAt: String

    enum CodingKeys: String, CodingKey {
        case id
        case userId = "user_id"
        case title
        case content
        case tags
        case audience
        case conversationId = "conversation_id"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

extension Document {
    /// 材料（给助手后续工作用），列表里带「内部」标记。
    var isInternal: Bool { audience == "internal" }
}

struct DocumentListResponse: Codable {
    let documents: [Document]
    let total: Int
}

struct CloudTag: Identifiable, Codable, Equatable {
    let name: String
    let count: Int

    var id: String { name }
}

/// 两标签在同一篇文档里共现（词云多选联动高亮用）。
struct TagEdge: Codable, Equatable {
    let a: String
    let b: String
    let count: Int
}

struct DocumentTagListResponse: Codable {
    let tags: [CloudTag]
    let edges: [TagEdge]
}

struct Agent: Identifiable, Codable {
    let id: String
    let userId: String
    let name: String
    let systemPrompt: String
    let summary: String?
    let model: String
    let paramsJson: String?
    let createdAt: String

    enum CodingKeys: String, CodingKey {
        case id
        case userId = "user_id"
        case name
        case systemPrompt = "system_prompt"
        case summary, model
        case paramsJson = "params_json"
        case createdAt = "created_at"
    }
}


/// 执行计划（todo）—— 服务端 GET /api/conversations/:id/plans
struct ConversationPlan: Codable {
    let goal: String
    let steps: [PlanStep]
}

struct PlanStep: Identifiable, Codable {
    let content: String
    let status: String
    var id: String { content + status }
}

struct RefreshTokenResult: Codable {
    let ok: Bool?
    let isAdmin: Bool?

    enum CodingKeys: String, CodingKey {
        case ok
        case isAdmin = "is_admin"
    }
}

struct CursorMessages: Codable {
    let messages: [Message]
    let hasMoreBefore: Bool
    let hasMoreAfter: Bool
    let oldestCursor: String
    let newestCursor: String
    /// 会话无痕标记（缺省=false）。各加载路径统一从此灌入 ChatViewModel。
    let ephemeral: Bool?

    enum CodingKeys: String, CodingKey {
        case messages
        case hasMoreBefore = "has_more_before"
        case hasMoreAfter = "has_more_after"
        case oldestCursor = "oldest_cursor"
        case newestCursor = "newest_cursor"
        case ephemeral
    }
}

/// 会话上下文用量与消耗金额 —— 服务端 GET /api/conversations/:id/usage
struct ConversationUsage: Codable {
    /// 当前上下文 token 数（最新一轮 prompt_tokens）
    let contextTokens: Int
    /// 上下文窗口上限（按模型档位，0=未配置）
    let contextWindow: Int
    /// 当前窗口消耗（元，主对话当前 session 部分）
    let windowCost: Double
    /// 会话消耗（元，主对话+后处理，不含子智能体）
    let conversationCost: Double
    /// 子智能体消耗（元，全会话累计）
    let subagentCost: Double
    /// 子智能体消耗（元，当前窗口内）
    let subagentWindowCost: Double
    /// 子智能体任务数
    let subagentCount: Int
    /// 会话合计 = conversationCost + subagentCost
    let totalCost: Double

    enum CodingKeys: String, CodingKey {
        case contextTokens = "context_tokens"
        case contextWindow = "context_window"
        case windowCost = "window_cost"
        case conversationCost = "conversation_cost"
        case subagentCost = "subagent_cost"
        case subagentWindowCost = "subagent_window_cost"
        case subagentCount = "subagent_count"
        case totalCost = "total_cost"
    }
}

// MARK: Share

struct DocumentShareResult: Codable {
    let id: String
    let token: String
    let url: String
}

// MARK: - 图床

struct UploadedImage: Codable {
    let imageId: String
    let url: String
    let mime: String
    let bytes: Int

    enum CodingKeys: String, CodingKey {
        case imageId = "image_id"
        case url, mime, bytes
    }
}

/// 图片库条目（`GET /api/images` 的 items 元素）
struct ImageAssetSummary: Identifiable, Codable {
    let id: String
    let url: String
    let mime: String
    let bytes: Int64
    /// chat | doc | local | web（聊天选图 / 文档配图 / agent 本地发现 / agent 网页发现）
    let source: String
    /// 后处理异步生成的简短描述（空 = 尚未生成或生成失败）
    let description: String?
    /// 是否曾被消息引用过：决定保留期（15 天 / 3 天），也决定删除会不会让对话裂图
    let referenced: Bool
    /// 是否已上传 DeepSeek Files（多模态输入用；本地副本始终保留）
    let hasFileId: Bool
    let lastUsedAt: String?
    let createdAt: String

    enum CodingKeys: String, CodingKey {
        case id, url, mime, bytes, source, description, referenced
        case hasFileId = "has_file_id"
        case lastUsedAt = "last_used_at"
        case createdAt = "created_at"
    }
}

struct ImageListResponse: Codable {
    let items: [ImageAssetSummary]
    let total: Int
}

// MARK: - Reminders

extension APIClient {

    func listReminders(status: String? = nil, limit: Int = 50, offset: Int = 0) async throws -> ReminderListResponse {
        var path = "/api/reminders?limit=\(limit)&offset=\(offset)"
        if let s = status { path += "&status=\(s)" }
        return try await get(path)
    }

    func ackReminder(id: String) async throws -> AckReminderResponse {
        return try await post("/api/reminders/\(id)/ack", body: [:])
    }

	func cancelReminder(id: String) async throws -> Reminder {
		return try await post("/api/reminders/\(id)/cancel", body: [:])
	}

	// MARK: Event Threads

	func listEventThreads(limit: Int = 50, offset: Int = 0) async throws -> AppEventThreadListResponse {
		return try await get("/api/event-threads?limit=\(limit)&offset=\(offset)")
	}

	func getEventThread(id: String) async throws -> AppEventThreadDetail {
		return try await get("/api/event-threads/\(id)")
	}

	// MARK: Persons

	func listPersons(limit: Int = 50, offset: Int = 0) async throws -> AppPersonListResponse {
		return try await get("/api/persons?limit=\(limit)&offset=\(offset)")
	}

	func getPerson(id: String, factsLimit: Int = 50, factsOffset: Int = 0) async throws -> AppPersonDetail {
		return try await get("/api/persons/\(id)?facts_limit=\(factsLimit)&facts_offset=\(factsOffset)")
	}
}

// MARK: Event Thread models

struct AppEventThread: Identifiable, Codable {
    let id: String
    let name: String
    let summary: String
    let memoryCount: Int
    let lastMemoryAt: String?
    let createdAt: String
    let updatedAt: String

    enum CodingKeys: String, CodingKey {
        case id, name, summary
        case memoryCount = "memory_count"
        case lastMemoryAt = "last_memory_at"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

struct AppEventThreadListResponse: Codable {
    let items: [AppEventThread]
    let total: Int
}

struct AppEventMemory: Identifiable, Codable {
    let id: String
    let content: String
    let topic: String
    let facts: [String]?
    let createdAt: String
    let updatedAt: String

    enum CodingKeys: String, CodingKey {
        case id, content, topic, facts
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

struct AppEventThreadDetail: Codable {
    let id: String
    let name: String
    let summary: String
    let memoryCount: Int
    let memories: [AppEventMemory]
    let lastMemoryAt: String?
    let createdAt: String
    let updatedAt: String

    enum CodingKeys: String, CodingKey {
        case id, name, summary, memories
        case memoryCount = "memory_count"
        case lastMemoryAt = "last_memory_at"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

/// `GET /api/artifacts/tags` 的响应（复用文档词云的同款模型）。
struct ArtifactTagListResponse: Codable {
    let tags: [CloudTag]
    let edges: [TagEdge]
}

