package web

import (
	"net/http"
	"net/url"
	"strings"

	langtag "golang.org/x/text/language"
)

type language string

const (
	english        language = "en"
	chinese        language = "zh-CN"
	languageCookie          = "cave_language"
)

var supportedLanguages = langtag.NewMatcher([]langtag.Tag{langtag.English, langtag.SimplifiedChinese, langtag.TraditionalChinese})

func explicitLanguage(value string) language {
	switch strings.ToLower(value) {
	case "en":
		return english
	case "zh", "zh-cn":
		return chinese
	default:
		return ""
	}
}

func chosenLanguage(r *http.Request) language {
	if r.Method == http.MethodGet {
		return explicitLanguage(r.URL.Query().Get("lang"))
	}
	return ""
}

func requestLanguage(r *http.Request) language {
	if lang := chosenLanguage(r); lang != "" {
		return lang
	}
	if c, err := r.Cookie(languageCookie); err == nil {
		if lang := explicitLanguage(c.Value); lang != "" {
			return lang
		}
	}
	if _, index := langtag.MatchStrings(supportedLanguages, r.Header.Get("Accept-Language")); index != 0 {
		return chinese
	}
	return english
}

func (lang language) T(en, zh string) string {
	if lang == chinese {
		return zh
	}
	return en
}

// Message translates strings produced by Cave. User text (including page and
// project titles, prompts and revisions) is rendered directly by templates.
func (lang language) Message(message string) string {
	if lang == chinese {
		if zh, ok := chineseMessages[message]; ok {
			return zh
		}
	}
	return message
}

// PreviewURL carries the current language to a preview opened outside the Cave shell.
func (lang language) PreviewURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("lang", lang.T("en", "zh-CN"))
	u.RawQuery = q.Encode()
	return u.String()
}

func pair(lang language, data any) view {
	return view{Lang: lang, Data: data}
}

// Switch on the current GET using query-only references: even an unusual
// request path cannot turn a switch into an external link. A POST result
// links to its GET view and never replays a submitted form.
func languageLinks(r *http.Request, v view) (string, string) {
	path := ""
	query := r.URL.Query()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		path = v.Back
		back, err := url.Parse(path)
		if err != nil || back.Host != "" || back.Scheme != "" || !strings.HasPrefix(back.Path, "/") || strings.HasPrefix(back.Path, "//") || strings.ContainsAny(back.Path, "\\\r\n") {
			back = &url.URL{Path: "/"}
		}
		path, query = back.EscapedPath(), back.Query()
	}
	query.Set("lang", "en")
	en := path + "?" + query.Encode()
	query.Set("lang", "zh-CN")
	return en, path + "?" + query.Encode()
}

var chineseMessages = map[string]string{
	"Sign in":               "登录",
	"Enter":                 "加入",
	"Entry queue":           "加入审核",
	"My Home":               "我的主页",
	"Links":                 "链接",
	"AI settings":           "AI 设置",
	"Create community":      "创建社区",
	"Root admin":            "站点管理",
	"Notifications":         "通知",
	"Review proposal":       "审核提案",
	"Create an account":     "创建账号",
	"Forgot password":       "忘记密码",
	"Verify email":          "验证邮箱",
	"Set a new password":    "设置新密码",
	"Check your inbox":      "请查收邮件",
	"Bad Request":           "请求有误",
	"Unauthorized":          "需要登录",
	"Forbidden":             "无访问权限",
	"Not Found":             "找不到此页面",
	"Conflict":              "版本冲突",
	"Too Many Requests":     "请求过多",
	"Service Unavailable":   "服务暂不可用",
	"Internal Server Error": "服务器出错",
	"pending":               "待审核",
	"approved":              "已批准",
	"rejected":              "已拒绝",
	"superseded":            "已被替代",
	"The selected revision was submitted. The live page did not change.":                                                               "已提交所选版本，审核通过后会更新已发布的页面。",
	"Saved privately. Your public homepage did not change.":                                                                            "已私下保存，公开主页未变更。",
	"Saved privately. The published page and any proposal are unchanged.":                                                              "已私下保存。已发布页面和提案都未变更。",
	"Saved privately and published to your public homepage.":                                                                           "已私下保存，并发布到你的公开主页。",
	"Draft restored to your last private save.":                                                                                        "草稿已恢复到上次私下保存的版本。",
	"Draft restored to the published version. Your private save is unchanged.":                                                         "草稿已恢复到已发布的版本。上次私下保存的版本未变更。",
	"Draft rebased onto the latest live version. Nothing was published.":                                                               "草稿已变基到最新线上版本。未发布任何内容。",
	"Draft restarted from the latest live revision. Chats and submitted proposals were kept.":                                          "已从最新发布版本重新创建草稿，并保留了聊天记录和已提交的提案。",
	"Last AI edit undone. The live page did not change.":                                                                               "已撤销上次 AI 编辑，线上页面未变更。",
	"Image added to your draft. Ask AI chat where to use it.":                                                                          "图片已添加到草稿。可以在 AI 对话中指定图片的使用位置。",
	"Cave could not complete the request.":                                                                                             "Cave 未能完成请求。",
	"This item does not exist or is not available to you.":                                                                             "此内容不存在，或你没有访问权限。",
	"You do not have permission to do that.":                                                                                           "你没有执行此操作的权限。",
	"This action no longer matches the current state, or there are no new changes. Reload and check the revision before trying again.": "页面状态已变更，或没有新的修改。请刷新并核对版本后重试。",
	"Invalid entry form.":                                                       "加入表单无效，请重新填写。",
	"This application is no longer pending.":                                    "此申请已处理。",
	"Invalid sign-in form.":                                                     "登录表单无效，请重新填写。",
	"Enter a valid email address.":                                              "请输入有效的邮箱地址。",
	"Account email is unavailable.":                                             "账号邮件暂不可用。",
	"Too many sign-in requests. Try again later.":                               "登录请求过多，请稍后重试。",
	"Too many email requests. Try again later.":                                 "邮件请求过多，请稍后重试。",
	"This email link is invalid, expired, or already used. Request a new link.": "邮件链接无效、已过期或已使用。请重新获取链接。",
	"Email or password is incorrect.":                                           "邮箱或密码不正确。",
	"Password saved. Sign in with your new password.":                           "密码已保存，请使用新密码登录。",
	"Sign-in is busy. Try again shortly.":                                       "登录服务繁忙，请稍后重试。",
	"Invalid revision form.":                                                    "版本表单无效，请刷新后重试。",
	"Select a valid base and draft revision.":                                   "请选择有效的基础版本和草稿版本。",
	"Confirm that you want to discard the stale draft edits.":                   "请确认要舍弃过期草稿中的修改。",
	"Invalid review form.":                                                      "审核表单无效，请刷新后重试。",
	"Choose approve or reject.":                                                 "请选择批准或拒绝。",
	"Choose a PNG, JPEG or GIF up to 2 MiB.":                                    "请选择不超过 2 MiB 的 PNG、JPEG 或 GIF 图片。",
	"Reload the editor before uploading an image.":                              "请刷新编辑器后再上传图片。",
	"Choose an image to upload.":                                                "请选择要上传的图片。",
	"The maximum image size is 2 MiB.":                                          "图片大小上限为 2 MiB。",
	"Could not read the image.":                                                 "无法读取图片。",
	"Choose a valid PNG, JPEG or GIF up to 16 megapixels.":                      "请选择不超过 1600 万像素的有效 PNG、JPEG 或 GIF 图片。",
	"This draft already has the maximum of 20 images.":                          "此草稿已达到 20 张图片的上限。",
	"Enter an OpenAI API key from the API dashboard, not an organization admin key or a ChatGPT sign-in token.": "请输入来自 OpenAI API 控制台的普通 API 密钥。组织管理员密钥和 ChatGPT 登录令牌不适用于此处。",
	"Enter an Anthropic API key from the Claude Console, not an admin key or a Claude sign-in token.":           "请输入来自 Claude Console 的 Anthropic API 密钥。管理员密钥和 Claude 登录令牌不适用于此处。",
	"Enter an API key from the DeepSeek Platform.":                                                              "请输入在 DeepSeek 开放平台创建的 API 密钥。",
	"Invalid credential form.":                                                            "凭据表单无效。",
	"The saved credential changed. Open AI settings and try again.":                       "已保存的凭据已变更。请打开 AI 设置后重试。",
	"Invalid remember credential option.":                                                 "保存凭据的选项无效。",
	"This Cave server cannot remember AI credentials.":                                    "此 Cave 服务器无法保存 AI 凭据。",
	"Sign in again to set an AI credential.":                                              "请重新登录以设置 AI 凭据。",
	"Cave could not save the credential. Try again with a valid credential.":              "凭据保存失败，请使用有效凭据重试。",
	"Enter an unexpired Codex access token, not your whole auth file or a refresh token.": "请输入有效期内的 Codex 访问令牌。请勿粘贴完整认证文件或刷新令牌。",
	"Invalid shared account form.":                                                        "共享账户表单无效。",
	"Choose one of the listed models.":                                                    "请从列表中选择模型。",
	"Connect your own API key or token before choosing a model.":                          "请先连接自己的 API 密钥或令牌，再选择模型。",
	"Invalid forum form.":                                                                 "论坛表单无效。",
	"Confirm that you want to delete this post.":                                          "请确认要删除此帖子。",
	"Invalid alias form.":                                                                 "昵称表单无效。",
	"Enter a title (up to 120 characters) and a post (up to 2,500 characters).":           "请填写标题（最多 120 字）和帖子正文（最多 2500 字）。",
	"Enter a comment up to 2,000 characters.":                                             "请输入评论（最多 2000 字）。",
	"Use up to 32 letters, numbers, spaces, hyphens or underscores for your alias.":       "昵称最多 32 个字符，仅可使用文字、数字、空格、连字符和下划线。",
	"Enter a title (up to 100 characters), description (1,000), help needed (500), and an absolute HTTP(S) or email link.": "请填写标题（最多 100 字）、简介（最多 1000 字）、所需帮助（最多 500 字）及完整的 HTTP(S) 或邮件链接。",
}
