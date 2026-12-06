# 在当前对话中编辑 Cave 个人主页

用当前 Agent 的 HTTP 工具执行以下步骤。也可以用终端中的 HTTP 客户端发送请求。以用户连接说明里的 Cave 站点地址作为 `ORIGIN`，例如 `http://localhost:8080`。如果地址是 localhost，请在能访问用户本机 Cave 的环境中操作。

## 连接

1. 向 `ORIGIN/api/agent/exchange` 发送 POST，JSON 请求体为 `{"code":"用户提供的一次性配对码"}`。**每个 POST** 都须带 `Origin: ORIGIN`（仅协议、主机和端口）和 `Content-Type: application/json`。
2. 从应答 `{"token":"…"}` 中取得凭据，只在当前会话私有状态中保存。后续请求发往同一站点，并加上 `Authorization: Bearer TOKEN`。不要跟随重定向，也不要在聊天回复、项目文件或日志中输出凭据。
3. 初次连接也走下面的消息流程。如果用户只发了连接说明，用“连接我的 Cave 主页”作为消息，读到文件后原样完成本轮。如果附有编辑要求，只登记编辑要求。不要把含配对码的连接说明作为消息上传。

## 每一轮主页对话

| 时点 | POST 路径 | JSON 请求体 | 应答 |
| --- | --- | --- | --- |
| 收到用户消息，开始处理前 | `/api/agent/messages` | `{"turn_id":"本轮 UUID","prompt":"用户的主页消息"}` | `{"revision_id":"当前版本","files":{"index.html":"…","site.css":"…"}}` |
| 工作完成 | `/api/agent/finish` | `{"turn_id":"同一 UUID","revision_id":"读取的版本","files":{"index.html":"…","site.css":"…"}}` | `{"revision_id":"已保存的版本"}` |

每条新消息生成一个小写 UUID。网络重试沿用原来的 UUID 和请求内容。登记消息会让用户的浏览器刷新预览，因此提问和修改请求都要先登记。

以本轮返回的文件为起点，仅做用户要求的改动。`finish` 接收**完整文件集合**，遗漏的文件会被删除。保留 `index.html`，使用相对路径和 UTF-8 的 HTML、CSS、JS、TXT 文件，总大小上限为 1 MiB。纯聊天直接回传本轮原文件。修改生效后浏览器会再次刷新，收到成功应答后再向用户报告结果。

## 冲突和中断

- 如果 `finish` 返回 409，用同一 UUID 向 `/api/agent/rebase` POST `{"turn_id":"本轮 UUID"}`。成功时读取返回的新版本和完整文件，在其上重新应用用户的要求，再提交一次。若仍返回 409，保留本地改动，并告知用户检查网页中的草稿。
- 已开始的回合若中断或无法完成，向 `/api/agent/finish` POST `{"turn_id":"本轮 UUID","revision_id":"本轮最近读取的版本","failed":true}`。
- 返回 401 表示配对码或连接已失效，请用户从个人主页重新授权并复制说明。
