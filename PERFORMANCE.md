# MAIL 读信速度和图文排版

## 1.15.0 首屏与正文

在本地模拟串行 IMAP 服务器，让文件夹查询比其他请求晚 350 毫秒。对比 1.14.2 和新版的启动逻辑，5 次测试中，30 封摘要和第一封小邮件正文就绪的中位时间从约 358 毫秒降到约 2 毫秒。首批 10 封的时间基本不变。这里仅测命令排队，未计入真实网络、登录、浏览器和 iCloud 处理时间。

另用同一台测试机交替运行两个版本的模拟邮箱。3 轮冷启动中，服务器单独返回能力列表时，首批可点击时间的中位数从 744 毫秒变为 668 毫秒。登录时附带能力列表时从 698 毫秒变为 703 毫秒。5 轮连续阅读中，首封邮件从点击到正文可见的中位数为 149 和 136 毫秒，普通切回已缓存邮件为 22 和 24 毫秒。各项结果有波动，无法据此推断所有场景都会变快。

列表预览只随现有后台请求返回。每封最多 96 个字符，跳过未准备好、已过期或不在当前页的邮件。预读不会打开外部图片，点击后才为正文分配本次阅读的图片访问标识。使用以下测试可在本地检查顺序及隔离行为。

~~~sh
go test -race -run 'Test(StartupBeforeFolderList|Preview|ReplyFlags|SentFlags|PhonePhoto|Mixed|SelectiveAlternative)' -count=5 .
python3 -B tools/mailbox_test.py
~~~

## 1.14 系列测试环境

在同一台 Linux 测试机上交替运行 1.13.0 和 1.14.0，使用无头 Chromium 和合成邮件。下表为每项 5 次测试的中位数，单位为毫秒。实际体验会受邮件内容、iCloud 响应、电脑负载、代理和图片网站影响。这里没有使用真实账户。

## 1.14.2 补充验证

- 模拟主连接正预读第一封邮件，已有的只读连接空闲。将主连接的回复推迟 500 毫秒后点击第二封邮件。1.14.1 的 5 次测试都等到了预读结束，1.14.2 的 5 次测试都在预读结束前返回了第二封正文。这个测试只验证请求排队，未计入真实网络和浏览器显示时间。
- 在同一页切换到已缓存的邮件，再让先前的下载结束，最后模拟鼠标悬停。符合复用条件的小邮件只取一次正文。列表失效后，旧辅助连接的结果不会作为新页面的预读内容。
- 用 30 张已显示的图和 1 张延迟到达的图检查排版。最后一张图到达时，新版无需为前 30 张图再复制样式。切换主题、调整栏宽或更新共用样式时仍会重新计算布局。

复测命令如下。第一项用手动放行模拟服务器回复的方式检查先后顺序，无需依赖计时精度。

```sh
go test -race -run 'Test(ClickWhilePrimaryWarms|LateHintAfterCachedSwitch|HelperPeek)' -count=10 .
python3 -B tools/artwork_test.py
python3 -B tools/layout_test.py v1.14.1
```

## 从点击到正文可读

| 读信操作 | 1.13.0 | 1.14.0 |
| --- | ---: | ---: |
| 首批列表显示后立即点最新一封 | 190 | 140 |
| 补齐列表 360 毫秒后点第二封 | 58 | 28 |
| 切回第一封 | 50 | 19 |
| 点一封网络很慢的邮件，50 毫秒后切回第一封 | 55 | 30 |
| 再次打开第二封 | 54 | 22 |

从点击计时，直到所选邮件的开头已经出现在可见阅读区。模拟 IMAP 中的普通邮件约 56 KiB，包含 8,192 行短文本。慢邮件的正文超过预读上限，额外延迟 800 毫秒。切回测试中，计时从第二次点击开始。两个版本都能先显示已在内存中的邮件。

本轮发现，即使网络传输已经结束，浏览器一次排完数千行也会延后首屏。对至少 16,384 个 UTF-16 代码单元且超过 320 行的纯文本，新版一次放入全部文字，先排开头，远处的段落按需排版，空闲时逐组补全。测试检查了全文、选中复制、打印样式和快速切换。短消息不需要这一步，不能据此推算短消息的加速幅度。

## 重开含 200 行表格的图文邮件

| 图文数据已到达，开始显示 | 1.13.0 | 1.14.0 |
| --- | ---: | ---: |
| 首段可见并适配阅读区 | 41.3 | 42.0 |
| 可供网页翻译的排版完成 | 146.2 | 74.8 |

先打开一次带有图片、背景图、链接和重复单元格的样本，再轮流重开，每次更换图片访问标识。首段出现的时间基本相同。新版合并重复样式，减少了生成可翻译视图的工作量。这里没有计算翻译服务耗时和外部图片传输时间。

## 首次打开收件箱

从扩展发出打开请求开始，分别记录首批列表可点和 30 封摘要补齐的时间。每轮重新启动本机进程和标签页，模拟连接耗时 240 毫秒，命令往返 120 毫秒，传输速率 4 MiB/s。先点最新一封，列表补齐后等 3.5 秒，再点第 19 封。这两次点信另行计时，终点是正文数据交给阅读页，未等待浏览器排版。

| 服务器的能力列表 | 版本 | 首批可点 | 补齐 30 封 | 点最新一封 | 点第 19 封 |
| --- | --- | ---: | ---: | ---: | ---: |
| 单独返回 | 1.13.0 | 654 | 754 | 119 | 30 |
| 单独返回 | 1.14.0 | 706 | 763 | 124 | 36 |
| 登录时附带 | 1.13.0 | 668 | 758 | 116 | 24 |
| 登录时附带 | 1.14.0 | 661 | 728 | 120 | 27 |

首次可点的时间没有稳定改善。单独返回能力列表时增加了 52 毫秒，登录同时返回时减少了 7 毫秒。首批摘要仍要等待建连、登录、选中收件箱和服务器返回数据。该项测试中有一部分运行时间与其他本地测试重叠，主机负载也会影响结果。

收件箱首批预读用同一个 IMAP FETCH 请求取回正文和附件结构。服务器未返回结构时才补查。翻页和鼠标停留时优先请求目标邮件，其他邮件的已读确认可以并行完成。同一封邮件的操作仍按顺序处理。预读使用 BODY.PEEK，不标已读，不请求外部图片，不写磁盘缓存。

## 排版检查与参考

- 参考 [Roundcube 对正文背景的处理](https://github.com/roundcube/roundcubemail/blob/362301fb176b99cdda648626101ef7dba6320a18/program/actions/mail/index.php#L1178-L1217)，区分整页背景与内部卡片。测试覆盖页面边缘、表格、渐变叠加图片、阴影和背景图延迟到达。
- 参考 [Nextcloud Mail 对图片宽高比的处理](https://github.com/nextcloud/mail/blob/b85409a4437a9e5102963580daec80fad4d9da72/src/util/imageAspectRatio.ts#L12-L25)，用邮件给出的有效宽高预留图片位置，并让响应式样式优先。切换宽窄阅读栏、深浅主题时，对照隔离视图和可翻译视图的实际尺寸与颜色，检查已翻译的文字仍然保留。
- 参考 [Proton Mail 对隔离阅读框高度变化的观察](https://github.com/ProtonMail/WebClients/blob/eda401b23cb2edbc4721c9bff401e7960bb36a5b/packages/mail-renderer/src/hooks/useObserveIframeHeight.ts#L23-L73)，将多次调整合并到一帧。发件人的原始 HTML 和样式表留在禁止脚本的隔离框内。MAIL 仅将允许的属性和本机图片用于阅读页。

这些测试比较同一封邮件在 MAIL 两个视图中的表现。不同客户端的字体、阅读宽度、网络和安全策略不同，无法保证与 iCloud.com 像素级一致。

## 在 Linux 上复测

需要本仓库的 1.13.0 标签、本版源码、Go、Python Playwright 和 Chromium。

```sh
work=$(mktemp -d)
mkdir "$work/base"
git archive v1.13.0 | tar -x -C "$work/base"
(cd "$work/base" && go test -c -tags measure -buildvcs=false -o "$work/old" .)
go test -c -tags measure -buildvcs=false -o "$work/new" .
python3 -B tools/reader_timing.py "$work/old" "$work/new"
python3 -B tools/startup_test.py "$work/old" "$work/new"
python3 -B tools/layout_test.py v1.13.0
python3 -B tools/appearance_test.py
```

---

# MAIL 1.13 打开收件箱与切换邮件

在同一台 Linux 测试机上用无头 Chromium 交替运行 1.12.0 和 1.13.0。下表均为每个版本 5 次测试的中位数，单位为毫秒，数值越小越快。测试只用合成数据，没有读取真实邮箱。iCloud 响应速度、本机负载、代理线路和邮件内容都会影响实际耗时。

## 连续点开邮件

| 操作 | 1.12.0 | 1.13.0 |
| --- | ---: | ---: |
| 列表可点后立即打开最新一封 | 236 | 208 |
| 列表补齐后停留 360 毫秒，再点第二封 | 106 | 66 |
| 切回刚看过的第一封 | 85 | 62 |
| 点到一封下载很慢的邮件，50 毫秒后切回第一封 | 1077 | 60 |
| 再次看第二封 | 88 | 78 |

这里从点击计到所选邮件的文本出现在可见阅读区，包含浏览器布局。第 4 项专门测试连续切换。把其中一封增大到超过 256 KiB，在 IMAP 返回其正文时额外等 800 毫秒。两版切回的目标都已在内存中。差距主要来自新版允许下一次点击先完成，慢邮件本身仍需传输。其他行没有刻意增加这段等待。

## 首次打开

从扩展发出打开本机阅读页的请求计时，直到出现可点击的列表或补齐 30 行。首次点开和稍后点开都从点击另行计时，终点是正文已交给阅读页。每轮新建本机进程和标签页，先点最新一封，列表补齐后再等 3.5 秒，直接点击第 19 封。

| 登录响应 | 版本 | 出现可读列表 | 补齐 30 封 | 点最新一封 | 点第 19 封 |
| --- | --- | ---: | ---: | ---: | ---: |
| 单独返回能力列表 | 1.12.0 | 849 | 917 | 163 | 29 |
| 单独返回能力列表 | 1.13.0 | 711 | 774 | 123 | 24 |
| 登录时附带能力列表 | 1.12.0 | 669 | 837 | 180 | 25 |
| 登录时附带能力列表 | 1.13.0 | 685 | 748 | 129 | 34 |

这两组测试使用本机消息、回环网页和实际 IMAP 客户端，服务器通过内存管道模拟。65 封纯文本邮件，每封约 56 KiB，另有上述切换测试指定的慢邮件。模拟建连 240 毫秒，命令往返 120 毫秒，传输速率 4 MiB/s。未计 Edge 本身的启动、外部图片和附件下载。两种登录响应分别模拟登录后单独请求 CAPABILITY 和登录时已经收到 CAPABILITY。两版都已具备内存预读，缓存命中或本机负载不同会影响结果，少量毫秒差距不代表稳定优势。

## 重开复杂图文邮件

| 浏览器中的显示进度 | 1.12.0 | 1.13.0 |
| --- | ---: | ---: |
| 可见至少一部分正文 | 66.7 | 52.6 |
| 适配阅读区宽高 | 364.6 | 52.7 |
| 可翻译视图完成首次缩放 | 364.7 | 159.1 |

使用 200 行表格、806 个元素的合成邮件，含图片、背景图和链接。从阅读页收到图文数据开始计时。第一次打开后，再用不同的图片访问标识交替重开 5 次。浏览器可能先露出一小段默认高度的内容，表中另外记录了宽高适配完成和网页翻译可以使用完整排版的时间。首次生成翻译视图仍需计算样式，可能比重开慢。此测试不包括网络或翻译服务用时。

## 实现与参考

- [Evolution 的 IMAP 连接调度](https://github.com/GNOME/evolution-data-server/blob/67e572175dba11912fd2dcb06958f3c8ef6d5a79/src/camel/providers/imapx/camel-imapx-conn-manager.c#L1094-L1169)提供了分配任务的参考。MAIL 在主连接上同步状态，每个阅读页最多按需增加一条只读连接。核对文件夹和 UIDVALIDITY 后才使用。辅助连接被拒绝时回退到主连接，暂停 5 分钟再尝试。
- [Nextcloud Mail](https://github.com/nextcloud/mail/blob/b85409a4437a9e5102963580daec80fad4d9da72/src/store/mainStore/actions.js#L1487-L1500) 和 [Roundcube](https://github.com/roundcube/roundcubemail/blob/362301fb176b99cdda648626101ef7dba6320a18/program/js/app.js#L2750-L2799) 的读信和提前取信流程提供了参考。MAIL 优先取最新一封，并按可见行、鼠标停留和已测传输耗时安排后续请求。首批列表无需等待 MIME 结构，已知无法拆分的大邮件跳过重复的结构查询。
- 同一封的读取可以合并。新选择到达时，旧选择的网络请求可以结束，但不能接管阅读区。预读使用 BODY.PEEK，不标记已读、不加载外部图片。显示给用户时才单独同步已读。翻译层只复用允许的样式属性，正文、翻译结果、图片地址和访问标识不会进入样式缓存。邮件不写入磁盘缓存。

## 复测 1.13.0

需要 Go、Python Playwright、Chromium 和带 1.12.0 标签的 Git 仓库。在 1.13.0 源码根目录执行以下命令。两个版本使用同一份模拟服务和计时脚本。

```sh
work=$(mktemp -d)
mkdir "$work/base"
git archive v1.12.0 | tar -x -C "$work/base"
cp startup_measure_test.go "$work/base/"
(cd "$work/base" && go test -c -tags measure -buildvcs=false -o "$work/old" .)
go test -c -tags measure -buildvcs=false -o "$work/new" .
python3 tools/reader_timing.py "$work/old" "$work/new"
python3 tools/startup_test.py "$work/old" "$work/new"
python3 tools/layout_test.py v1.12.0
```

# MAIL 1.12 首次打开收件箱

从收藏夹发出打开本机页面的请求开始，计时到 Chromium 中出现可点击的邮件行。每轮都新建标签页和本机进程，没有上次打开时留下的邮件。第一行出现后立即点开最新一封，同时记录完整的 30 行何时进入列表。再等 3.5 秒，直接打开第 19 封，不做悬停。打开正文的时间从点击单独算起。

| 模拟服务器的登录响应 | 版本 | 出现可读列表 | 列表补齐 30 封 | 立即打开最新一封 | 停留后打开第 19 封 |
| --- | --- | ---: | ---: | ---: | ---: |
| 单独返回能力列表 | 1.11.0 | 1067 ms | 1067 ms | 189 ms | 159 ms |
| 单独返回能力列表 | 1.12.0 | 706 ms | 825 ms | 163 ms | 24 ms |
| 登录时附带能力列表 | 1.11.0 | 1016 ms | 1016 ms | 190 ms | 167 ms |
| 登录时附带能力列表 | 1.12.0 | 686 ms | 848 ms | 158 ms | 22 ms |

同一台 Linux 测试机、同一个无头 Chromium 进程，两个版本交替运行，各取 5 次的中位数。使用 65 封约 56 KiB 的合成纯文本邮件。以固定的 240 毫秒模拟建连，每个 IMAP 命令往返 120 毫秒，传输速率 4 MiB/s。使用真实的本机消息帧、本机阅读页和 IMAP 客户端，模拟服务器在内存中运行。脚本同时检查邮件顺序、当前选择和未读数。计时不包括 Edge 本身的启动、外部图片或附件下载。

这是模拟网络下的对照。第 19 封在新版中有时间完成预读，跳读、附件多、网络慢或缓存失效时仍需等待。首次打开仍要连接 iCloud。实际耗时取决于服务器、网络和本机负载。

- [Thunderbird Android 的列表读取](https://github.com/thunderbird/thunderbird-android/blob/fb74f0127de26d34b8ce0ea5897ed500ec32c389/legacy/core/src/main/java/com/fsck/k9/mailstore/DefaultMessageListRepository.kt#L46-L59)使用本地数据库，[IMAP 同步](https://github.com/thunderbird/thunderbird-android/blob/fb74f0127de26d34b8ce0ea5897ed500ec32c389/backend/imap/src/main/java/com/fsck/k9/backend/imap/ImapSync.kt#L61-L101)会区分列表、正文和较大的部分。MAIL 借鉴分阶段取得内容的做法，保留仅在当前连接内存中复用邮件的设计。
- 已有凭据时，MAIL 在浏览器打开阅读页的同时连接和登录。登录后先选收件箱，最新 10 封和其余最多 20 封的摘要使用不重叠的范围，一次发出两组请求。第一组先到就可以点开。后一组和文件夹列表不用等正文预读或已读回执。若数量变化或结果不完整，重新请求完整列表。
- 空闲时分组预读当前页小邮件，额外预算为 2 MiB。正文预读使用 BODY.PEEK，只有实际点开才标为已读和请求外部图片。未命中时，若与正在预读的 UID 不重叠，可以提前发出读取请求。仍然只用这一页的 IMAP 连接。

## 复测首次打开

需要 Go、Python Playwright 和 Chromium。在 1.12.0 源码根目录执行以下命令。两个版本使用同一份测试程序，旧版不改产品代码。

```sh
work=$(mktemp -d)
mkdir "$work/base"
git archive v1.11.0 | tar -x -C "$work/base"
cp startup_measure_test.go "$work/base/"
(cd "$work/base" && go test -c -tags measure -buildvcs=false -o "$work/old" .)
go test -c -tags measure -buildvcs=false -o "$work/new" .
python3 tools/startup_test.py "$work/old" "$work/new"
```

# MAIL 1.11 翻页和打开邮件

使用同一台 Linux 测试机和 95 封合成邮件，每次模拟 IMAP 往返等待 120 毫秒，传输速率为 4 MiB/s。下表为各版本运行 5 次的中位数，单位为毫秒。计时从本机程序收到请求开始，到返回列表或已解析正文为止。包含序列化，不包含浏览器绘制、外部图片、连接和登录时间。

| 操作 | 1.10.2 | 1.11.0 |
| --- | ---: | ---: |
| 首次获取列表 | 248.08 | 245.10 |
| 在某封邮件悬停后打开相邻一封 | 141.88 | 0.87 |
| 切换到下一页 | 245.79 | 0.20 |
| 立即打开下一页的第一封 | 219.91 | 0.88 |
| 返回上一页 | 245.72 | 0.74 |
| 重新打开上一页读过的邮件 | 356.85 | 1.12 |

这里测量的是**预取完成后**的等待时间。测试在各步骤间留出了约 400 至 500 毫秒供后台准备。新版用空闲时间提前取回数据，增加了一部分网络流量。第一次打开、快速连续翻页、搜索、缓存过期、大邮件、服务器响应较慢时，仍可能等待网络。未经真实 iCloud 账户测速。

- 参考 [Mailspring 的正文缓存](https://github.com/Foundry376/Mailspring/blob/0c27be2da5cba18e03b258ac399b6a049c0face4/app/src/flux/stores/message-store.ts#L322-L346)和[列表快捷操作](https://github.com/Foundry376/Mailspring/blob/0c27be2da5cba18e03b258ac399b6a049c0face4/app/internal_packages/thread-list/lib/thread-list-quick-actions.tsx)，复用已读过的正文，并允许不打开邮件直接操作。
- 参考 [Proton Mail 的列表预加载](https://github.com/ProtonMail/WebClients/blob/eda401b23cb2edbc4721c9bff401e7960bb36a5b/applications/mail/src/app/hooks/mailbox/usePreLoadElements.ts#L23-L70)和[阅读位置预取](https://github.com/ProtonMail/WebClients/blob/eda401b23cb2edbc4721c9bff401e7960bb36a5b/applications/mail/src/app/hooks/conversation/useCategoryViewConversationPrefetch.ts)，优先获取可能马上要读的邮件，跳过已缓存内容。
- MAIL 用自己的 Go IMAP 逻辑实现。缓存只留在本机进程内，按连接、文件夹和 UIDVALIDITY 隔离。普通列表最多保留 3 页、每页 30 封、有效期 60 秒。移动或删除后作废旧分页。预取正文使用 BODY.PEEK，外部图片只在实际阅读时请求。

复测时，在两个独立的源码目录中使用 1.11.0 的 comparison_test.go。旧版设置 MAIL_BASELINE=1 跳过尚未支持的下一页提示。

```sh
# v1.10.2
MAIL_PAGES=1 MAIL_BASELINE=1 go test -tags measure -run '^TestCompare$' -v -count=5 .
# v1.11.0
MAIL_PAGES=1 go test -tags measure -run '^TestCompare$' -v -count=5 .
```

# MAIL 1.10 转发附件测试

在同一台 Linux 测试机上，用脚本模拟 Edge 的本机消息协议，转发一个 14,000,000 字节的合成文件。两个版本各运行 3 次。每次都在模拟发送端逐字节核对附件。

| 准备转发附件 | 1.9.0 | 1.10.0 |
| --- | ---: | ---: |
| 本机消息请求次数 | 72 | 36 |
| 双向通信量（含消息头） | 37,351,736 字节 | 15,124 字节 |
| 准备耗时中位数 | 940 毫秒 | 63 毫秒 |

1.9 需要分块下载到浏览器，再分块交回本机程序。1.10 直接把解码后的数据写入本机发送缓冲区，浏览器只接收文件信息和进度。计时从请求第一块数据开始，到附件准备完毕为止。数据源在内存中，未计入实际 iCloud 收发、页面绘制或最终邮件编码。实际耗时受电脑和网络影响。

# MAIL 1.9 打开速度对照

在同一台 Linux 测试机上，使用 1.9 的 comparison_test.go 分别测试 1.8.0 和 1.9.0。每版运行 5 次，下表为中位数。模拟 IMAP 服务器每次往返 120 毫秒，传输速度 4 MiB/s，按客户端请求提供邮件结构。测试数据为虚构邮件。

| 本机程序操作 | 1.8.0 | 1.9.0 |
| --- | ---: | ---: |
| 登录后读取收件箱列表 | 243.35 毫秒 | 243.43 毫秒 |
| 悬停预读后打开 | 1.01 毫秒 | 0.60 毫秒 |
| 直接打开未预读的小邮件 | 145.01 毫秒 | 149.04 毫秒 |
| 打开带 3 MiB PDF 附件的邮件 | 267.40 毫秒 | 147.87 毫秒 |

带附件的测试信少了一次查询邮件结构的网络往返。普通邮件和列表变化较小。悬停预读后的单次结果在 0.31 到 11.05 毫秒之间，有波动。计时从本机程序收到请求开始，到正文或列表数据可返回为止，不包含启动、登录、浏览器绘制、外部图片加载或附件下载。真实邮箱速度还取决于网络和邮件结构。

复测时将 1.9 的 comparison_test.go 复制到 1.8 源码的临时副本，分别在两个版本的目录中运行以下命令。

```powershell
go test -tags measure -run '^TestCompare$' -count=5 -timeout 90s -v .
```

另有 TestOpenBeforePrefetchCompletes 模拟服务器暂缓交付另一封邮件的情况。测试检查已返回的正文能否立即打开，同时确认只有打开的邮件会标为已读。

# MAIL 1.4 打开速度测试

这次优化主要针对连续切换邮件和带文件附件的邮件。对一封未预读的小邮件，MAIL 仍要先从 iCloud 获取正文。

## 本地对照结果

同一台 Linux 测试机上分别运行 MAIL 1.3 和 1.4 的本机邮件程序。测试使用模拟 IMAP 服务器、虚构账号和合成邮件，未访问真实邮箱。每条命令模拟 120 毫秒的网络往返，传输速度设为 4 MiB/s。每组运行 5 次，表中为中位数，四舍五入至毫秒。

| 操作 | 1.3 | 1.4 |
| --- | ---: | ---: |
| 已登录后读取收件箱列表 | 379 毫秒 | 253 毫秒 |
| 打开已预读的第一封 | 16 毫秒 | 2 毫秒 |
| 立即切到另一封已预读邮件 | 134 毫秒 | 2 毫秒 |
| 再次打开刚读过的邮件 | 14 毫秒 | 1 毫秒 |
| 先悬停再打开列表中较靠下的邮件 | 172 毫秒 | 2 毫秒 |
| 直接打开尚未预读的普通邮件 | 184 毫秒 | 168 毫秒 |
| 打开带 3 MiB 模拟 PDF 附件的邮件 | 1215 毫秒 | 278 毫秒 |

计时从本机程序收到请求开始，到生成可交给 Edge 的响应结束。未计入启动程序、登录、鼠标停留、预读、浏览器排版绘制、外部图片下载以及后台已读确认时间。因此，表中的 2 毫秒只代表正文返回时间。真实体验取决于网络、电脑、服务端响应以及邮件结构。

测试邮箱有 9 封邮件，使用同样的约 62 KB HTML 正文。带附件的测试信有一个标记为 PDF 的合成文件，编码后约 4 MiB。先加载列表，等待 450 毫秒后连续读取两封，第二封在第一封的已读回复到达前点开。悬停场景在 1.4 发送预读提示后等待 320 毫秒再计时，1.3 空等相同时长。单独的浏览器测试验证了停留约 140 毫秒后发出提示。没有预读时，小邮件仍需一次往返。无法拆分的大邮件可能因多一次结构查询而更慢。

## 依据与具体取舍

- [iCloud 网页版阅读邮件](https://support.apple.com/zh-cn/guide/icloud/mm6b1a0b80/icloud)和[下载附件](https://support.apple.com/zh-cn/guide/icloud/mm6b1a4d4d/icloud)分别说明了选信阅读和点选文件下载的操作。Apple 未在这两篇文档中说明网页端如何预取。MAIL 使用 [IMAP FETCH](https://www.rfc-editor.org/rfc/rfc9051.html#section-6.4.5) 查询邮件结构，优先传输文字和正文所需的内嵌图片，能分离的文件留到下载或转发时再取。
- [Outlook 缓存 Exchange 模式](https://support.microsoft.com/en-us/outlook/turn-on-cached-exchange-mode)会使用本地副本并与服务器同步。MAIL 只在本次连接的内存中复用近期内容，没有离线邮箱数据库。
- [Gmail 客户端同步指南](https://developers.google.com/workspace/gmail/api/guides/sync)建议缓存近期邮件，并用轻量请求同步变动。[Gmail 附件接口](https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.messages.attachments)也支持单独获取附件。MAIL 复用已解析的正文，当同一文件夹、页码和邮件编号范围稳定时，刷新只重新取回编号与标记。若编号对不上，就重新加载这页的发件人、主题和时间。
- [Apple 邮件隐私保护](https://www.apple.com/legal/privacy/data/en/mail-privacy-protection/)可以通过中继在后台获取远程内容。MAIL 没有 Apple 的隐私中继，因此预读不会联系图片服务器。只有实际打开后才按原设置自动加载外部图片。

## 复测

源码包内的 comparison_test.go 只在启用 measure 构建标签时运行。在 Windows PowerShell 中进入 1.4 源码目录，按 BUILD.md 准备 Go 依赖，执行以下命令。

```powershell
go test -tags measure -run '^TestCompare$' -count=5 -timeout 90s -v .
```

复测 1.3 时，把同一个 comparison_test.go 复制到 1.3 源码目录，进入该目录后执行以下命令。环境变量仅用于关闭旧版不支持的悬停提示。

```powershell
$env:MAIL13_BASELINE = '1'
go test -tags measure -run '^TestCompare$' -count=5 -timeout 90s -v .
Remove-Item Env:MAIL13_BASELINE
```

每行 METRIC 的数值单位是毫秒。list、ready、rapid、again、hover、cold、large 依次对应表格的七行。测试只监听临时回环端口，使用模拟凭据。
