# 从源码构建 MAIL

使用 Go 1.26.12。源码中不含私钥、账户或用户邮件。项目依赖版本见 go.mod 和 go.sum，第三方许可见 NOTICES.txt。下列命令在项目目录中的 Windows PowerShell 运行。

```powershell
go mod download
go mod verify
go test ./...
go vet ./...
go run github.com/tc-hib/go-winres@v0.3.3 simply --icon edge/icon256.png --arch amd64,arm64 --manifest gui --product-name MAIL --file-description MAIL --original-filename MAIL.exe --file-version 1.15.0 --product-version 1.15.0
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
go build -buildvcs=false -trimpath -ldflags="-s -w -H=windowsgui" -o MAIL.exe .
```

ARM64 设备将 GOARCH 设置为 arm64。go-winres 只用于生成信封图标和 Windows 资源。跳过这一步也可以构建，图标和程序清单会不同。双击 EXE 会执行与 `--setup-favorites` 相同的首次设置。便携模式需显式指定 `--portable`。请保持 edge/manifest.json 中的公钥与 transport.go 中允许的扩展来源一致。

由 GitHub Actions 发布的 MAIL.exe 和 MAIL-arm64.exe 都包含 edge 目录以及 NOTICES.txt。自动更新用的 ZIP 沿用 1.6 的文件结构，包含同一架构的 MAIL/MAIL.exe、MAIL/Edge-AddOn/edge 下的扩展资源、使用说明和第三方许可。1.7 起，更新 ZIP 不再包含 CMD 脚本。请勿在发布包中加入 native-host.json、PublicImages.json、updates.json 或任何本机配置。

性能对照、参考文档和复测命令见 PERFORMANCE.md。

## 检查入口

- main_windows.go 使用 Windows 凭据管理器，负责打开 Edge 及当前用户的本机消息注册。clipboard_windows.go 仅在首次设置时向 Windows 剪贴板写入扩展目录。程序没有开机自启逻辑。
- favorites.go 安装本机程序、嵌入的扩展和本机消息清单。固定目录位于当前用户的本地应用数据目录。扩展使用 Edge 的 nativeMessaging 权限来启动程序，不写入收藏夹和 Edge 配置文件。
- release.go 从仓库 1518874974 查询最新正式版，要求两个下载均由 GitHub Actions 上传。除 HTTPS 和固定下载地址外，还核对 API 摘要、SHA256SUMS.txt 中的 ZIP 校验值、PE 架构和扩展清单。更新依赖现有文件名及目录结构。调整扩展文件集合、权限、公钥或 CSP 前，需先发布兼容原格式的过渡版本。
- update.go 在安装目录加跨进程锁，准备带版本号的程序，逐项替换扩展资源，最后原子替换 native-host.json。失败时使用当前程序嵌入的资源恢复。更新过程不读取 Windows 凭据、不运行压缩包内的脚本。edge/open.js 在最后一个 MAIL 标签页关闭后请求重新加载扩展。
- app.go 限定浏览器可调用的操作，负责认证和会话变更。transport.go 处理回环接口、请求来源和扩展消息。web.go 绑定本机阅读页和凭据版本，每个读信标签页由一个扩展本机消息连接维护。打开本机页时，程序可并行建立同一凭据版本的 IMAP 连接。edge/ 下是全部页面资源。
- imap_profile.go 选择 IMAP 登录用户名。收藏夹版仅在需优先使用完整地址时，在安装目录写入 `imap-full` 标记，内容只有 Windows 凭据的 8 字节写入时间戳。凭据版本匹配时才采用该顺序。退出时删除，读写失败不影响登录。便携模式不写此标记。
- priority.go 让新选择取代未完成的旧请求，读取期间释放窗口锁，响应前复核账户和选择。spare.go 管理按需打开的只读连接，核对文件夹和 UIDVALIDITY，辅助连接失败后回到主连接。原生和本机网页入口共用同一套选信逻辑。
- mail.go 和 folders.go 负责 IMAP。startup.go 处理收件箱首批列表、补齐和空闲预读。pages.go 在内存中缓存最多三页摘要。operations_test.go 使用本地 IMAP 模拟服务器，覆盖翻页、标记和移动、复制结果不完整、废纸篓确认及文件夹管理等操作。reading.go 逐封接收只读预取结果，管理当前文件夹的内存缓存与已读确认。prepared.go 负责预先解析正文和每次打开时刷新图片访问标识，sections.go 根据 BODYSTRUCTURE 识别附件并复用分段读取计划。parse.go 提取 MIME 正文和附件。render.go 和 render_css.go 过滤图文内容并匹配内嵌资源，pictures.go 负责受限的 HTTPS 图片获取。image_proxy.go 和 image_proxy_windows.go 处理代理选择，cached_images.go 负责短时内存缓存，public_images.go 负责只读缓存的验证和过期检查。send.go 在本机估算附件编码、换行和邮件头的大小，发送时再核对 MIME 编码后的整封大小和服务器声明的 SIZE，通过 STARTTLS 发信，SMTP 确认后单独保存副本。
- upload.go 在内存中按顺序接收浏览器发来的分块，核对一次性标识、偏移量和文件长度。download.go 通过 IMAP BODY.PEEK 分段读取附件，保持同一 MIME 解码器。用户选择下载邮件时，通过分块接口返回完整的 RFC 822 原件。转发时，stageAttachment 直接在本机内存中合并原附件和新上传的文件，只返回元数据。attachments_test.go 使用模拟数据检查文件边界、整封大小、传输损坏和账户切换。
- 测试只连接内存管道和本机测试服务。没有真实凭据，不向外部发送邮件。Linux 下可以运行测试和交叉编译，Windows 凭据读写和 Edge 扩展安装需在 Windows 中另行验证。

运行 `node tools/launch_test.js` 可验证模拟扩展启动、标签页关闭和更新流程。如需复测前端，可在安装 Python Playwright 和 Chromium 后运行 `python tools/browser_test.py`。浏览器请求在本地拦截，使用模拟数据验证回复、二次确认、快速切换、移动、断线恢复和附件大小提示。此测试不需要 iCloud 账号。收件箱启动和连续读信计时使用 `startup_measure_test.go`、`tools/startup_test.py` 与 `tools/reader_timing.py`。运行 python3 -B tools/appearance_test.py 可用合成邮件测试多层背景、主题切换、窄屏图片、表格和翻译视图。图文排版计时见 `tools/layout_test.py`，运行方法见 [PERFORMANCE.md](PERFORMANCE.md)。

## 阅读页回归测试

Windows 托管测试机使用独立 Edge 配置文件和虚构邮箱。在首次启动测试后，`tools/check-reader.cjs` 从固定收藏入口进入本机阅读页，用另一个测试扩展修改正文，并在图片请求被拦截的情况下验证隔离加载与比例。测试还会模拟升级前的旧后台。测试程序不会读取 Windows 凭据。只有带 `reader_smoke` 标签的 Windows 测试构建才包含该入口。

`image_tunnel_windows.go` 在系统返回一个合格的合成 IPv4 地址时检查实际路由、虚拟网卡属性与地址，绑定来源地址和出站网卡。直接输入的保留地址、混合解析结果中的虚拟地址和网关不会进入这个分支。测试覆盖模拟网卡、Windows 本机套接字绑定及普通网卡拒绝路径，真实代理还取决于用户配置。

### 实现参考

| 项目 | 参考内容 |
| --- | --- |
| [Mailspring](https://github.com/Foundry376/Mailspring/blob/0c27be2da5cba18e03b258ac399b6a049c0face4/app/internal_packages/message-list/lib/adjust-images.ts#L27-L47) | 区分尺寸单位，限制图片宽度并保留比例 |
| [Thunderbird Android](https://github.com/thunderbird/thunderbird-android/blob/fb74f0127de26d34b8ce0ea5897ed500ec32c389/legacy/ui/legacy/src/main/java/com/fsck/k9/view/MessageWebView.kt#L35-L79) | 分开处理内嵌资源和网络图片 |
| [Roundcube](https://github.com/roundcube/roundcubemail/blob/362301fb176b99cdda648626101ef7dba6320a18/program/lib/Roundcube/rcube_washtml.php#L413-L470) | 根据资源用途过滤外部地址 |
| [Proton Mail](https://github.com/ProtonMail/WebClients/blob/eda401b23cb2edbc4721c9bff401e7960bb36a5b/packages/mail-message/src/helpers/message/trackers.ts#L10-L40) | 跟踪资源与可见图片分开计数 |
| [Mihomo 地址池](https://github.com/MetaCubeX/mihomo/blob/d3dadabf36a8bc9b957f3b023e2b41d47cc17cd0/component/fakeip/pool.go#L169-L189) · [TUN 配置](https://github.com/MetaCubeX/mihomo/blob/d3dadabf36a8bc9b957f3b023e2b41d47cc17cd0/config/config.go#L1690-L1716) · [Wintun](https://github.com/WireGuard/wintun/blob/ec0a6b98456fe1ba52567bb2add4bbf5f64315a1/driver/wintun.inf) | 合成地址分配、预留地址与 Windows 虚拟网卡类型 |

## 正文显示回归测试

使用合成邮件即可复测，无需登录。安装 Go、Chromium、Python Playwright 和 Pillow 后，在仓库根目录运行下列命令。

```sh
python3 -B tools/canvas_test.py
python3 -B tools/bands_test.py
python3 -B tools/artwork_test.py
python3 -B tools/geometry_test.py
python3 -B tools/appearance_test.py
python3 -B tools/typography_test.py
python3 -B tools/mailbox_test.py
python3 -B tools/layout_test.py
```

- 颜色测试检查正文、两侧和底部的实际像素，覆盖透明背景、白色外表格、相邻色块、渐变和独立页脚。另用 Go 生成样本，在隔离阅读和可翻译视图分别模拟图片到达与长译文。可运行 `python3 -B tools/canvas_test.py v1.14.0` 对照旧前端。旧版会触发断言。
- 分段背景测试检查相邻色块和表格行的边缘，包含普通头图、浅色卡片和白底页脚作为对照。图片测试覆盖高分辨率图片、多套尺寸、备用图片、网络中断、重试和快速切信。给这两个脚本传入 `v1.14.1` 可复现旧版问题。
- 字体测试对照隔离视图与可翻译视图，检查字号、行距、制表符和多行摘要。邮箱测试使用合成收件箱，覆盖桌面和窄屏布局、刷新、五种邮件状态、延迟预览、跨页隔离、收件人展开和密送保护。
- 几何测试在两种主题下改变窗口宽度，比较两个视图的列宽、外边距、内边距、边框和文字位置。
- 发布流程中的 `tools/check-reader.cjs` 在 Windows 上使用安装后的 Edge 扩展和临时测试邮箱。除了原有的翻译和图片检查，还在深浅主题下验证深色模板的左右和底部像素、不同颜色的第二行及浅色页脚。检查失败会阻止该次自动发布。仅使用 `paper_samples_test.go` 生成的测试邮件，截图只在内存中处理。

## 发布新版本

使用新的版本号更新扩展清单、版本说明和下载链接，提交到 main 后，在该提交上创建并推送对应的正式版本标签，例如 `v1.15.0`。推送到 main 会在临时 Windows 环境测试首次及重复启动，不会创建 Release。

GitHub Actions 会核对标签和扩展版本，运行测试、构建两个 Windows 版本，核对单文件下载与自动更新包中的程序一致并计算 SHA-256。Windows 测试会在临时目录切换到打包的 x64 程序并通过本机管道核对版本。发布任务只读取同一次构建的产物，使用 GitHub 提供的短期令牌创建 Release。不需要在仓库中保存个人令牌或邮箱密码。标签对应的提交发生变化时会中止发布，已有 Release 不会被覆盖。

可在干净的 Linux 检出目录运行 `python3 tools/release.py v1.15.0` 做本地验证，版本号须与当前提交上的实际标签一致。需要 Go、Git、Node.js 和 Python 3.10 或更新版本。此命令只生成 dist 文件夹中的文件。

如需补齐历史标签对应的空草稿，可以从 main 手动触发 Publish MAIL 并指定已有版本标签。该模式只上传文件，保留草稿状态供核对。对已发布的版本或已有附件的草稿会停止操作。
