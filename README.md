# NSpark

NSpark 是使用 Go 和 NSGo 原生界面的 Windows 桌面启动器。当前可搜索开始菜单应用与 Windows 设置，管理已安装插件，并支持 `.nspp` 本地包预览/安装、授权、内容匹配、动态搜索及原生 TSX 插件运行；部分插件会话、市场和开发者工具能力已接入，具体实现与未验收范围见下文各节。

## Windows 开发

当前工程基线为 Go 1.27.4 和 NSGo 0.5.0，以 `go.mod` / `go.sum` 为准；后续 NSGo API 和工具命令均按 0.5.0 核对。使用已安装的 NSGo CLI，先用 `nsgo version` 确认版本，在仓库根目录运行：

```powershell
nsgo dev -target native -host 127.0.0.1 ./cmd/nspark
```

NSGo 使用 `cmd/nspark/nsgo.yaml` 注入应用标识，启用重复启动的单实例转发。直接 `go build ./cmd/nspark` 适用于编译检查，但不会读取该配置。

当前按模块顺序在本地 `master` 分支推进；确需多分支并行时按模块使用 `feat/<module>`、`fix/<module>` 等名称，分别验证后整合。不将初始化分支长期用作开发主线，也不因此改动远端分支。

搜索支持名称、别名和离线拼音。输入 `设置`、`shezhi` 或 `shez`，可找到系统设置、远程设置、高级显示设置和 NSpark 设置。NSpark 设置也能从托盘打开，可选择跟随系统、浅色或深色主题，偏好保存在本机；托盘“插件管理”直接打开设置中的插件分组。内置设置始终只有一个实例，分离后再次打开会聚焦原窗口。

启动器使用带描边和阴影的图标网格，默认展示两行，可展开查看更多结果。←/→ 和 Tab/Shift+Tab 逐项循环，↑/↓ 在行间移动并尽量保列。按 Enter 或点击打开。Esc 先清空搜索，再隐藏面板；关闭面板也只隐藏，不退出。隐藏会清空查询，重新唤起时显示本次运行中成功打开过的最近使用。默认用 Alt+Space 唤起，可在“设置 → 通用”修改；如果快捷键被占用，托盘菜单会提示，并提供“修改呼出快捷键”和备用打开入口。

开始菜单应用先按名称参与搜索，再在后台补充从本机提取的实际应用图标。提取不了时使用随应用打包的 [nsgo-iconify](https://github.com/ayangweb/nsgo-iconify) 通用图标；系统设置也使用内置图标。拼音索引基于 [Unicode Unihan 主读音数据](internal/search/NOTICE)，不要求联网，不做短语多音字消歧。

## 设置面板与独立窗口

设置默认复用启动器卡片、宽度与顶部栏，仅替换正文并增高。搜索栏和设置顶栏的空白区域支持系统拖动；输入、返回和菜单按钮不抢占拖动。失焦隐藏后，通过快捷键、托盘或重新打开恢复最后原点，不按增高后的正文重新居中；尺寸仍由内容决定，并约束在工作区内。

- 在内嵌设置按 `Ctrl+D`，或选择顶部菜单的“分离窗口”，创建带任务栏入口的唯一普通设置窗口，主面板返回搜索。再次打开设置只聚焦这个窗口；关闭后才允许重新创建。
- 内置设置分离通过显式页面状态重挂实现：保留分组、插件详情选择和应用级后台预览，不跨窗口迁移 Holder、菜单、风险确认弹层、焦点或滚动位置。插件运行会话采用另一条原地分离路径，见“独立插件窗口与多实例”。
- 独立窗口支持系统标题栏控件与缩放，关闭、`Ctrl+Q` 或菜单“结束运行”会结束唯一设置会话并清理其预览，但不会退出宿主；返回搜索、失焦隐藏、分离或保存主题不会结束会话。

## 呼出快捷键

设置“通用 → 基础”的呼出快捷键行参考 ZTools，点击录入框后输入组合，主键释放时提交；右侧快捷设置提供 Alt+Space、Ctrl+Space 和恢复默认。

- 支持 NSGo 0.5.0 Windows 实际可注册的键名格式：修饰键组合或独立 F1–F24。Esc 取消录入，Tab/Shift+Tab 取消后继续导航；不支持双击修饰键、多步序列或裸普通键。格式合法不表示未被系统或其他应用占用。
- 录入期间暂停 NSpark 自己的呼出键，避免组合先被全局注册截获；不监听或拦截第三方键盘。候选优先按物理 Code 匹配释放，主 Enter 与小键盘 Enter 不能互相提交。Windows 在提交边界核对自身窗口的实际键盘焦点，拒绝换焦时的合成 KeyUp；仅在录入期间每 100 毫秒检查焦点，补足尚无候选时的取消。取消、失焦、隐藏、离开通用分组或结束正文会归还暂停责任并停止检查，分离设置和主题重建不会转移全局注册的应用级所有权。
- 只有候选收到平台 `Registered` 状态且 KV 接受写入后，界面才发布新配置；重复请求在变更完成前被拒绝。注册拒绝、3 秒超时或保存失败保留原配置，并重新注册原键；恢复也可能冲突或超时，此时明确提示通过托盘重新设置。当前绑定迟到注册成功会清除自己的不可用告警，保留历史候选失败原因，不保存已超时候选。
- NSGo 会重新登记整组快捷键，因此更新及恢复**不是无间隙的原子替换**。成功替换后旧组合释放；失败后保存值不变不代表原键已恢复可用，须查看当前状态。
- 偏好保存在应用私有 KV；缺失、读取失败或不支持的保存值回到 Alt+Space。恢复默认删除该键。NSGo 文件后端异步落盘，接口接受不等于已验证即时落盘或异常退出后的重启恢复。

## 开机自动启动

设置“通用 → 基础”的“开机自动启动”开关沿用 ZTools 的通用设置行，通过 NSGo 的系统登录启动设置生效；Windows 下对应当前用户的 Run 项。

- 开关只显示系统查询确认后的实际状态：应用启动和进入通用页时读取，切换写入后重新读取；确认前保持旧显示并禁用重复操作，不乐观翻转。
- 系统未实际启用（例如“启动应用”或策略关闭）、关闭未生效或 3 秒内没有确认时显示固定原因，不把请求值当结果；迟到答复不会覆盖后续操作。
- 应用启动只读取状态，只有用户切换开关才修改系统启动项。自动化测试注入查询和写入边界，不触碰真实启动项；原生 Run 项行为属于 Windows 实机验收范围。

2026-12-08 的隔离正式应用验收使用独立应用标识，通过设置页开启后系统 Run 项出现对应的 `NSpark.exe --nsgo-launched-at-login`，界面显示“登录系统后将自动启动 NSpark”；再次关闭后 Run 项与 `StartupApproved` 条目均删除，界面恢复“登录系统时不会自动启动 NSpark”。两张截图已目视核对；未使用正式应用标识，未验证登录后实际自启与“启动应用”策略禁用场景。

## 匿名统计标识

通用设置的匿名统计行提供“重置匿名标识”：保存新随机标识后丢弃旧标识的待发送事件，并请求取消进行中的发送；不会开启已关闭的统计，不会修改其他配置，也不声称删除历史聚合数据或撤回已被远端接收的报告。保存失败保留旧标识，页面只显示固定错误并允许重试，不显示匿名标识或底层存储错误。

当前宿主尚未注入远端统计 `Sender`，没有实际统计上传；本地开关、标识重置及队列测试不等于服务端匿名聚合验收。NSGo 的本地 KV 写入接受也不代表已验证异常退出后的持久化。

## 诊断导出

关于页导出诊断时先预览完整快照，默认只包含宿主版本、平台和更新状态；插件公开信息与最近固定错误文案需主动勾选。取消或离开关于页会清空选择，主题或后台状态变化不会替换正在预览的快照。已验证 Windows 原生焦点、键盘/指针选择、浅深色显示和取消路径；系统保存框与真实磁盘保存的原生验收仍未完成。

已添加备份与诊断的标准 Windows 文件框集成用例：仅向测试 panel 所有、同进程的 Win32 文件框发送控件消息，选取/保存目标限定为 `t.TempDir()` 内的自制文件；不使用文件选择器或保存 hook，不发送全局键鼠输入。测试设计包含取消、中文/空格文件名、导出内容与预览一致、加密备份导入及错误口令保旧。2026-12-12 本机运行发现文件框被另一进程的 `PulseFolderPickerWindow` 替换，两项用例明确跳过，不等于这些路径已通过原生验收；测试不会关闭替换程序或更改系统配置。

在使用标准 Windows 文件框的交互桌面运行（NSGo 0.5.0 从测试包目录调用）：

```powershell
Push-Location internal/settings
$previousGoFlags = $env:GOFLAGS
$previousDialogs = $env:NSPARK_TEST_FILE_DIALOGS
try {
    $env:GOFLAGS = "$previousGoFlags -mod=readonly -tags=integration".Trim()
    $env:NSPARK_TEST_FILE_DIALOGS = '1'
    nsgo test -target windows -timeout 90s -run '^TestNative(SettingsBackupFileDialogs|DiagnosticsFileDialog)$'
} finally {
    $env:GOFLAGS = $previousGoFlags
    $env:NSPARK_TEST_FILE_DIALOGS = $previousDialogs
    Pop-Location
}
```

如已有 `-tags`，需把 `integration` 合并到原标签。未启用环境开关、无头运行或检测到外部替换文件框时跳过；标准文件框打开/应答超时仍属于失败，不能以跳过掩盖。

## 本地加密设置备份

设置页可将主应用允许的偏好导出为本地口令加密文件。当前格式固定为 Argon2id（64 MiB、3 轮、4 lanes）与 AES-256-GCM；导入只接受本版本生成的 KDF 参数、最多 1 MiB 文件和最多 1024 字节口令，避免由未认证文件头选择高资源消耗参数。导入先通过 JSON Schema、严格 Base64 和 AEAD 校验，再校验完整设置白名单；错误口令或无效备份不会写设置。备份不包含插件数据或密钥，不会上传，也不能替代尚未完成的多设备端到端同步协议。

文件入口在解析前有界读取；设置快照的读取与恢复留在图线程，加解密在单次后台任务中执行。主题重绘保留任务和输入，离开通用页或点击“取消操作”后不交付解密结果，也不发起新的保存请求；已经打开的系统文件框仍需关闭，保存目标预检会拒绝已取消请求。已获预检批准并开始写入的保存无法承诺撤销。Argon2 本身不可中断，取消后必须等当前固定成本计算退出才允许重试，正文销毁会等待后台清理。设置恢复逐键执行，不保证存储失败时的事务原子性。

## 插件隐藏恢复期

设置“通用 → 基础”的“插件隐藏后保留”控制内嵌插件失焦隐藏后的会话保留时间，默认 5 分钟；可选立即关闭、1、5、15、30 分钟。保存失败保留原值并显示固定提示，默认值通过删除 KV 键表示。该期限只决定隐藏后的关闭时机，不改变 Esc、结束运行、进入设置或应用退出立即关闭会话的规则；修改只影响之后的隐藏，已在计时的期限不重排。

## 本地插件安装预览与确认

打开 NSpark 设置的“插件”分组，通过右上角“更多 → 导入本地插件”选择一个 `.nspp` 包。宿主在后台检查包格式、兼容性及解包边界，展示名称、简介、ID、当前/待装版本、来源文件名和声明能力；点击“安装”只打开风险提示，明确确认后才提交安装登记。

- 当前接受 NSGo **0.5.0**、`hostApiVersion=1` 和宿主已实现的能力声明。运行会话按清单声明与已授予能力交集开放 `plugin.storage`、`network`、`system.openURL`、`filesystem.read`、`filesystem.write`、`window.create/manage` 与 `process.launch`；未知及未授予能力拒绝。Host API 标记仍是内部兼容版本，不表示其他候选 API 已实现。
- 已安装且启用的记录会以名称、描述、关键词和插件 ID 出现在启动器搜索中；禁用记录不参与搜索。点击后在主面板内建立 NSGo 原生 TSX 运行会话；插件可在 Host 管理下创建子窗口和启动清单登记的包内辅助程序。文件读写只开放普通文件绝对路径，单次最多 32 MiB、每会话最多 4 项并发操作，超额请求拒绝；这不是逐路径 ACL 或 OS 沙箱。子窗口和辅助程序已通过定向测试，Windows 原生界面验收仍需单独完成。
- 安装记录位于 NSGo 应用数据目录下的 `plugins`。新安装默认启用并进入搜索；更新保留旧启用状态、旧代码版本和现有数据。同版本不覆盖，预览后的事务冲突必须重新预览。
- 风险弹层的取消、遮罩和 Esc 只关闭弹层；返回搜索或关闭主面板只隐藏并保留当前预览，唯一设置会话“结束运行”、关闭独立设置或退出应用才会取消相关工作并清理本次暂存。准备/提交限时 30 秒，预览闲置 10 分钟后取消；已越过提交点的操作按真实提交结果报告。
- “本地插件安装暂不可用”不等于安装根恢复失败。页面按实际原因区分配置/策略、平台、安装目录访问、锁占用、会话关闭、恢复失败及无效记录/事务日志，并禁用导入。锁占用时正常退出其他 NSpark 实例再重试；恢复或记录错误先退出、备份并核对数据，不手动删除锁、版本目录或事务证据。
- 源包或安装文件访问失败提示检查文件及读写权限，不据此推断安装根损坏。安装根恢复失败优先于普通清单冲突，不误报为可重新预览；普通预览冲突仍允许重新选择包。独立设置的选择器结果只激活唯一设置窗口，不回流主面板。
- 一次只保留一个安装预览，重复输入不替换或自动排队。源包不删除，来源只记录文件名；来源信息不证明发布者身份，路径检查也不是 OS 强隔离。
- 完成页只表示安装登记完成，不授予能力、不执行插件或辅助程序。提交后收尾失败与不确定状态会分别提示；需要恢复时停止继续安装，不猜测删除版本或事务证据。

已接线启动参数与 NSGo `OnOpenFiles` 的共同接收路径，但本轮不注册 Windows 文件关联。生产接收函数测试不等于初次启动、单实例文件转交或真实双击交付已经实测。

## 已安装插件详情、启用状态与卸载

设置“插件”列表项可进入右侧详情，从详情右上角“插件设置”下拉切换“启用插件”，通过“打开”按钮运行，或通过“卸载”按钮打开二次确认。层级与操作参考 ZTools：详情覆盖当前右侧内容，保留设置侧栏，默认复用同一主面板的宽度与位置，只有明确分离才新开设置窗口；运行可从详情工具栏或搜索结果发起，也可在详情中单独清除数据。

- 详情展示名称、简介、ID、版本、来源、声明能力及已确认的启用状态。启用让记录进入搜索并可点击运行，但不会授予能力或改变安装内容；只应启用可信来源的插件。
- 详情工具栏“打开”只对已启用且稳定的记录可用，复用搜索结果的内嵌运行入口，不新开窗口。打开失败只显示固定提示；从详情打开的会话退出后回到搜索，重新进入设置仍保留当前详情选择。
- 状态动作复用安装器的唯一后台 worker；图线程只提交用户看到的完整记录和明确目标值，不打开文件。开关不乐观更新，后台确认后才同步详情、列表和搜索；忙碌或需要恢复时拒绝继续更改。
- 未提交失败或不确定结果保留原记录和最后一次有效搜索；已确认发布但收尾失败仍应用新状态，并提示重启检查，不把成功禁用误报为回滚或继续保留搜索入口。展示状态与有效搜索候选各自按 Revision 前进，后续忙碌或失败快照不会吞掉已确认的搜索更新，旧候选也不会覆盖新索引。
- Esc 先关闭下拉，再从详情返回插件列表，之后才返回搜索。宿主的返回或隐藏保留当前详情；“结束运行”才销毁正文。主题重绘和主面板重新挂载不会重置详情选择。

底层 `Store.SetEnabled` 仍是宿主内部合同，不是公开 Host API：

- 调用方必须提供明确读取的完整安装记录；与内存快照及磁盘 `current.json` 任一字段不一致都拒绝，不按 ID 或事务 ID 自动切换版本。只改变 `enabled`，保留版本、目录、事务、清单、来源和数据；事务 ID 不是状态修订号，不能识别完全相同记录的往返变化。
- 启用前复核实际清单、宿主兼容性、安全版本路径、非空普通入口（至多 128 MiB）和可选普通图标；不读取或执行入口正文，也不解码图标。禁用可在已打开的 Store 中绕过损坏版本内容，但记录、current、安装根与版本目录仍需合法。
- 同值请求完成对应复核后不写文件。替换报错按完整 current 判定未发布、已发布或不确定；发布后的取消或收尾错误不伪装成回滚。不确定或收尾失败会阻止继续写入，须显式恢复。
- 不复用会删除版本目录的安装回滚。只有本次确实独占创建的状态临时文件可由本次调用清理；残留证据不按名称或内容推断删除。`Recover`/重开仍完整复核 current 及实际版本，健康状态可重新加载，损坏证据须先修复；本轮不放宽恢复检查。

`Enabled` 是静态发现、内部读取和内嵌运行的门槛，不是能力授权、代码可信证明或 OS 安全边界。新安装默认启用，更新保留已有状态。

## 卸载已安装插件

详情右上角的“卸载”按钮只打开二次确认；取消、遮罩和 Esc 不提交，确认后才由安装器唯一后台 worker 移除插件。

- 卸载先关闭同一插件当前的运行会话，再移除 `<id>` 下所有已安装版本与 `current.json`；默认保留插件持久化数据，用户可在确认框中显式选择“同时删除插件数据”。安装根中的无关文件不受影响。
- Store 的提交点是把整个插件目录原子重命名到 `staging/nspark-uninstall-<transactionID>`：重命名前失败保留完整安装，重命名后即使删除残留失败也不会留下没有 `current.json` 的半删除插件目录。内存或磁盘记录发生变化时拒绝卸载，不按 ID 猜测目标。
- 提交后的残留清理失败会如实报告“已卸载但清理失败”，阻止后续写入并提示重启；`Recover` 只清理命名合法、非链接的卸载暂存，成功后重新加载 Catalog。以上验证不能外推为断电一致性或 OS 强隔离。

## 已安装入口只读基础

`internal/plugin/install` 的 `Store.ReadBundle` 提供宿主运行适配器使用的内部读取合同；图形宿主经安装器只读转交接入，但它不是公开插件接口：

- 只接受已提交且明确启用的记录，调用方必须提供固定事务 ID。读取前后比较磁盘 `current.json` 与内存中的完整安装记录；状态不一致时拒绝，不自动切换版本、启用插件或执行恢复。这不是对版本目录所有文件的完整性验证。
- 重新解析实际清单并检查宿主兼容性；通过安装根约束读取，逐段拒绝链接、Windows junction、其他重解析点和特殊文件。图标只检查文件，不解码。
- 清单和 bundle 的字节上限由调用方显式传入，分别不得超过 1 MiB 和 128 MiB 的工程上界；同时检查句柄大小和实际读取量。成功只返回固定版本记录的深复制及非空、有效 UTF-8 源码，句柄在返回前关闭。
- 不解析或执行 JavaScript，不创建 TSX 运行时、不授予能力、不改变安装或用户数据。启用状态与宿主支持能力都不代表用户授权；读取检查不证明代码可信，也不消除同一用户并发篡改或提供 OS 强隔离。

新安装默认启用并进入搜索；用户可在设置详情中禁用，已启用插件可从详情工具栏或搜索结果运行。

## 已安装包内资源只读基础

`Store.ReadResource` 是宿主内部的包内资源读取合同，不等同于通用文件 API：

- 与 `ReadBundle` 共用固定版本复核：只接受已安装、已启用且事务 ID 精确匹配的记录，读取前后比较完整 `current.json`，重新核对实际清单与兼容性。不自动启用、授权、恢复或切换版本；更新后使用旧事务的读取会失败。
- 路径是最多 1024 个 Unicode 字符的包内规范相对文件路径，拒绝穿越、绝对路径、URL、Windows 特殊路径和非规范写法，不做清理、URL 或百分号解码；`%`、`#` 仅作为文件名字面字符。文件名大小写沿用本地文件系统语义，不是按大小写隔离的权限白名单；本接口也不是公开资源 URI 协议，不应直接暴露给插件。
- 清单和资源字节上限由调用方显式提供，工程上界分别为 1 MiB 和 128 MiB。资源可为二进制或空文件；逐段拒绝链接、junction、其他重解析点及特殊文件，检查实际句柄和读取量，返回前关闭本次文件和版本目录句柄。
- 成功返回记录深复制、请求路径及独立字节；失败不返回部分内容。不解析、执行或解码资源，不返回文件句柄，不改变安装或用户数据；仍不消除同一用户 TOCTOU、硬链接及原地内容篡改，也不提供完整性认证或 OS 沙箱。

**该读取层不拦截 NSGo 的 `asset:`、媒体或 WebView。** NSGo 0.5.0 的 `Sandbox.Modules` 只能额外允许导入，不能删除默认导出；`WithFetcher` 仅覆盖 TSX fetch 的 HTTP(S) 路径。字体注册和 `console` 仍缺少公开的会话级撤销或过滤接口；正式入口按 D-30 接受这一残余风险，并在标准日志出口截断和限速插件 `console` 输出。

## 内嵌插件运行

`internal/plugin/runtime` 与 `internal/app` 的插件运行器把已启用插件接入主面板。它仍不是完整公开 SDK；2026-12-08 经 D-30 接受 NSGo 0.5.0 的残余边界后，正式入口才允许执行真实安装包：

- 点击已启用搜索结果后，宿主在图线程外通过安装器的只读转交读取固定事务版本，再在图线程挂载 `tsx.Sandboxed` 正文；不新开窗口或任务栏入口。点击即计入最近使用，随后启动失败不撤销记录。加载限时 10 秒；超时、读取失败、挂载失败或脚本结束只结束当前正文并显示固定提示，不展示脚本异常原文或路径。
- 插件 bundle 可导入宿主实际注册的 NSGo 沙箱模块。正式运行时注册 `nsgo/ui` 的基础组件（Button、Input、Switch 等）；`tsx.SandboxModules` 中的其他模块名只有在宿主导入对应注册包后才可解析，未注册模块会在加载时结束当前会话，宿主只显示固定提示。正文在主面板内使用确定高度，可承载滚动或自适应布局。
- Esc、返回按钮或菜单“结束运行”关闭会话并回到搜索。主面板失焦隐藏后默认保留会话 5 分钟，期间通过快捷键或托盘恢复同一正文；期满关闭并回到搜索。恢复期可在“设置 → 通用 → 基础”配置为立即关闭、1、5、15 或 30 分钟，修改只影响之后的隐藏；应用退出不恢复会话。
- 普通会话只开放清单声明且已授予的能力：插件持久化、网络、受限 scheme 的系统链接、通用文件读写、宿主管理子窗口和清单登记的包内辅助程序；入口 Host 只提供对应入口数据，动态搜索只开放查询桥。子窗口和辅助程序由实例 owner 管理，插件会话关闭时回收；它们不是 OS 沙箱。运行限制不代表性能验收结果。
- `entries[]` 可声明 `mode: "none"`。用户显式选择匹配结果后，宿主在不显示插件页面的隐藏窗口中运行一次性任务；任务最长 30 秒、最多并发 4 项，插件最后调用 `host.post("plugin.entry.complete")` 通知宿主回收。禁用、卸载、事务变化与应用退出会取消任务。该合同不提供 `backgroundRunning`、常驻服务或 OS 强隔离。
- 隐藏保留期间会话仍存活。当前未实现 `backgroundRunning` 声明，也不保证隐藏时暂停插件定时器或降低调度；不能把恢复期保留视为后台运行授权。更新确认已接入受控数据迁移：应用关闭并等待目标插件会话后，在隐藏窗口中运行仅开放 `plugin.storage` 与完成通知的迁移入口；成功后由 `ConfirmWithDataMigration` 联合提交代码版本与数据代次，失败时回滚。相关安装层、`installflow` 与应用层测试已覆盖迁移和恢复路径；Windows 实机窗口、断电/强杀及跨资源 crash consistency 尚未验证。该应用级恢复协议不代表跨资源原子性。
- 正式入口在标准日志出口对 `console` 输出做 8 KiB 单行截断和每秒 256 KiB 窗口限速，超出部分丢弃并在每个窗口提示一次；其他 NSGo 日志原样输出。该限速只在 `cmd/nspark` 安装，不改动测试或其他入口的全局 logger。

**D-30 接受的残余风险：** NSGo 0.5.0 的 WebView 仍可打开 `data:`、`blob:` 和 `about:` 页面，来源与受限顶层导航有 Access 检查，但不覆盖全部子资源；媒体 `asset:` 路径不受普通 capability 检查；字体注册是宿主级副作用；`console` 原文日志可被大量产生；原生组件与字体解析漏洞可能影响宿主进程。空能力不等于完整的资源、网络或日志隔离，该入口不是 OS 沙箱，也不证明任意来源插件可安全执行；只应启用可信来源的插件。当前没有通过源码过滤、修改全局模块表或替换 NSGo 后端来绕过这些边界，也不自动启用或执行任何真实用户插件。

## 独立插件窗口与多实例

- 内嵌插件按 `Ctrl+D` 原地转为独立窗口，保留同一窗口、会话和正文状态，不像内置设置那样重挂页面。独立窗口恢复原生边框、阴影、系统三按钮、任务栏入口与缩放约束，默认普通层级，可手动置顶。
- 默认允许重复打开、重复分离为多个实例；清单显式声明 `singleton` 时复用已有加载中或运行中的实例，并交付新的入口参数，加载期只保留最新一次进入。多实例的持久化数据按插件 ID 共享，临时页面状态不强制共享。
- 独立窗口的 Esc、`Ctrl+Q`、菜单“结束运行”或系统关闭只结束自身实例，不主动打开搜索，也不退出宿主；失焦、隐藏和最小化不套用内嵌恢复期限。用户下次主动唤起时才进入搜索。
- Windows 通过按插件 ID 生成的 `AppUserModelID` 设置任务栏身份，同一插件使用相同身份，不同插件使用不同身份；插件图标加载失败不阻塞分离。该接线不代表任务栏视觉分组已完成实机验收。

2026-12-12 的三个 Windows 原生回归验证了正式窗口编排下的分离输入保留、显式单例复用和入口参数重入，插件会话仍使用隔离假对象。Windows 属性层另用两个本测试创建的隐藏 HWND 验证 AUMID 读回、窗口间隔离和更新，并补充 32/64 位 `PROPVARIANT` 布局回归。未使用真实用户插件；任务栏分组观感、DPI/多屏、物理快捷键与拖缩仍需独立验收。

## 插件临时目录

已声明并获授 `plugin.storage` 的普通插件会话，可用 `host.call("plugin.storage.getTempDirectory", {version: 1})` 查询自身的临时目录，返回 `{version: 1, path: string}`。请求不接受路径、插件 ID 或其他字段；方法沿用存储桥的 25 秒协作式超时和每会话 4 个并发操作上限，并随会话关闭撤除。类型声明包含在 `nspark/storage` 的 DTO 中，不新增运行时 JS 模块。

- 目录位于安装根的 `plugin-temp/<id>`，同插件多实例共享，不与 `plugin-data/<id>` 的持久化 KV、迁移代次或安装文件混用。关闭单个实例不会删除其他实例正在使用的目录。
- 每次安装存储生命周期内，首次查询会清理该插件上次遗留的临时目录；后续查询保留内容。正常关闭安装存储只清理本次实际交付过的目录，卸载也清理对应临时目录，均不删除持久化数据。不会扫描删除其他未请求插件的残留；强杀/断电不能保证即时清理。
- 路径必须保持为真实目录；检测到链接、重解析点或已交付目录被替换时拒绝查询/清理。清理失败返回错误而不是宣称完成；重启后首次访问可重新处理该 ID 的旧残留。这不是对同用户进程恶意并发篡改的 OS 隔离保证。
- 查询目录不授予 `filesystem.read/write`，使用通用文件 Host 方法仍须各自的能力授权；受控辅助程序可把该路径作为普通参数。动态搜索与受控数据迁移均不开放该方法，临时数据不迁入新持久化代次，也不保证跨重启可用。

## 本地插件项目、预览与打包

`nspark-dev create` 在不存在的新目录中创建最小原生 TSX 项目，包括 `manifest.json`、`src/main.tsx`、项目说明和项目自身的 `.gitignore`。默认插件版本为 `0.1.0`，不声明能力、不生成图标；已有目录即使为空也拒绝。

`nspark-dev pack` 使用 NSGo 0.5.0 的公开 `tsx/bundler.Compile` 编译源码，生成标准 ZIP `.nspp`，再调用正式包准备流程复核。它不执行源码、bundle 或辅助程序，不运行 npm/shell，不联网，也不需要签名密钥。

`nspark-dev preview` 用 NSGo 0.5.0 的 `tsx/bundler.CompileHot` 编译项目，并在独立原生窗口中运行。保存项目内 TSX、清单或资源后，预览会重新编译并热更新；它不安装、不写正式安装目录、不改插件版本。窗口顶部可切换跟随系统/浅色/深色主题和默认/云母/亚克力/云母（Mica Alt）窗口材质，便于检查插件在不同外观下的样式。预览只支持 Host API `1`、NSGo `0.5.0` 且不声明能力的项目，窗口外壳也不是 NSpark 启动器本身。

在仓库根目录运行，目标项目与输出的父目录必须已存在：

```powershell
go run ./cmd/nspark-dev create -id dev.example.minimal -name "示例插件" -host-api 1 -nsgo 0.5.0 .\minimal
go run ./cmd/nspark-dev preview .\minimal
go run ./cmd/nspark-dev types .\minimal
go run ./cmd/nspark-dev pack -output .\minimal.nspp .\minimal
go run ./cmd/nspark-dev check -host-api 1 -nsgo 0.5.0 .\minimal.nspp
go run ./cmd/nspark-dev test-install -host-api 1 -nsgo 0.5.0 .\minimal.nspp
```

- 预览默认打开 `860×640` 的独立窗口，可用 `-width` / `-height` 调整，`-source` 指定源入口，`-theme` 和 `-material` 指定初始主题/材质；关闭窗口或按 Ctrl+C 结束。
- 打包固定使用本轮支持的 Host API `1` 与 NSGo **0.5.0**，无需重复指定；create/check/test-install 仍显式提供兼容性参数，示例值不是已发布接口的声明。
- 打包源入口默认 `src/main.tsx`，可用 `-source` 指定项目根内规范相对路径；清单 `entry` 是包中生成的 JS 文件名。不会把 bundle 写回源目录，只写入调用方指定的输出。
- 清单声明的图标自动包含；其他资源用重复的 `-resource <根内路径>` 显式包含，目录递归收集，同一文件只写入一次。不会默认打包整个源码树、`.git`、`.env` 或本地凭据；显式资源及源码引用仍需开发者检查。
- 读取、目录扫描和归档写入有开发限额；异常路径、链接、特殊文件及大小写冲突会被拒绝。已有普通输出会被同目录 rename 替换；替换失败时旧包保持不变。检查不是 OS 沙箱，不对抗同一用户并发篡改，也不承诺断电原子性。
- 成功信息在句柄和暂存释放后输出；若最终文件已生成但清理或终端输出失败，命令返回失败并报告副作用。

这是本地项目创建、热预览、类型提示、编译、资源检查、包校验、安装演练、日志查看和目录校验工具；插件模板已包含发布 CI 工作流，先运行 `test-install` 再发布 `.nspp` Release 资产。图形宿主已接入安装确认、能力授权、内容匹配和内嵌运行。专用 `run` 命令与完整公开 SDK 尚未实现；TSX 编译通过不等于原生插件 UI 运行通过。

### 插件内置图标

插件运行时和 `nspark-dev preview` 共用 `internal/plugin/tsxicons` 注册表，内置 `github.com/ayangweb/nsgo-iconify/icons/lucide v0.1.0` 的完整 Lucide 图标集。TSX 组件接收 `icon` 属性时可直接使用 Iconify 的 kebab-case 名称：

```tsx
<Button text="首页" icon="house" />
<Button text="设置" icon="settings" />
```

映射由 `go generate ./internal/plugin/tsxicons` 从固定依赖生成；升级图标依赖后重新生成。未注册的名称不会绘制图标。

### 编辑器类型提示

插件项目包含 `tsconfig.json`，`nspark-dev create` 和 `nspark-dev preview` 会生成 `.nsgo/types` 下的 NSGo / `nsgo/ui` 类型声明，也可手动刷新：

```powershell
go run ./cmd/nspark-dev types .\minimal
```

GoLand 打开项目后会自动读取 `tsconfig.json`；若类型提示没有刷新，重启 GoLand 的 TypeScript 服务。`nsgo/ui` 的事件参数有明确类型，例如 `Input` 的 `onChange={({ value }) => ...}` 中 `value` 是 `string`，不会再报 `TS7031`。

## 本地插件包校验

`nspark-dev check` 校验本地 `.nspp` ZIP 的结构、解包限额、根 `manifest.json`、清单引用和兼容性。不要求签名或逐文件哈希；只写入独立暂存目录，不安装、不执行包内代码，也不联网。校验成功后会先清理暂存，再报告结果。

```powershell
go run ./cmd/nspark-dev check -host-api 1 -nsgo 0.5.0 .\example.nspp
```

`-host-api` 和 `-nsgo` 必填，当前与清单值精确匹配；上述值仅用于示例，不代表图形宿主已发布 Host API。能力支持集默认为空，可用重复的 `-capability <name>` 声明宿主支持哪些能力。这不授予插件权限。直接运行编译后的 `nspark-dev` 时，退出码 `0` 表示通过，`1` 表示校验、I/O 或清理失败，`2` 表示用法错误。

当前检查的是暂行格式，不验证插件代码的行为，也不解码图标；开发校验限额不是正式安装配额。

## 本地安装演练

`nspark-dev test-install` 在新建的临时安装根中演练首次版本提交、目录重新读取，以及可选的同一插件版本更新。首装沿用正式 Store 的默认启用策略，更新保留当前启用状态和旧版本；启用只控制后续搜索/运行入口，不授予能力。命令要求显式提供宿主兼容性参数，不执行插件或辅助程序、不联网，也不接触正式用户安装目录。只有临时 Store 关闭且文件清理成功后才报告通过；关闭失败或提交状态不确定时保留现场并报错。

```powershell
go run ./cmd/nspark-dev test-install -host-api 1 -nsgo 0.5.0 .\example.nspp
go run ./cmd/nspark-dev test-install -host-api 1 -nsgo 0.5.0 -update .\example-1.1.0.nspp .\example.nspp
```

本命令验证的是内部安装目录、版本指针和启用状态，不创建运行会话，不能替代图形宿主的安装确认测试或运行测试。Store 使用 Windows 进程锁和文件替换原语，但不执行数据迁移，也不提供 OS 沙箱、跨资源原子事务或断电一致性保证。

## 同步基础模块（尚未接入应用）

`internal/syncremote` 提供 WebDAV 对象与 GitHub 自有仓库文件的读写适配器，不是可启用的同步功能。它不加密、不保存凭据、不创建后台任务；后续调用方必须在用户主动启用同步且本地加密成功后才能发送载荷。

- 只接受无内嵌凭据、查询串和片段的 HTTPS 目标，禁止所有重定向；每次请求受调用方取消及 20 秒超时约束。错误不回显目标路径、凭据或响应正文。
- WebDAV 更新要求单个强 ETag，首次创建使用 `If-None-Match: *`；读写响应缺少可用强 ETag 时失败。当前单一 envelope 最多 768 KiB，WebDAV 适配器读写也使用同一上限，不创建目录，也不能保证忽略条件头的服务端安全。
- GitHub 使用默认分支的 Contents API，更新传入读取所得 blob SHA，创建不携带 SHA，新版本从 `content.sha` 获取。按 [GitHub Contents API 小文件边界](https://docs.github.com/en/rest/repos/contents?apiVersion=2022-11-28#get-repository-content)，当前保守限制为 1,000,000 字节；不实现大文件 raw/blob 路径或仓库级事务。
- 所有写入都必须带条件，失败不会自动覆盖重试。提交后响应丢失可能意味着远端已写入，调用方必须重新读取核对，不能把错误当作“远端未改变”。本地 TLS 服务器和注入传输测试不能替代真实 WebDAV/GitHub 兼容性验收。

`internal/syncproto` 的 `Encode` / `Decode` 只编解码候选外壳：通过 JSON Schema、严格 JSON 和规范 Base64 检查结构与大小；算法标识和正整数载荷 schema 版本仅作不透明字段保存。不能把格式校验当作加密或认证证明。

另提供尚未接入应用的 `Cipher.Seal` / `Cipher.Open` 候选加密层：

- 固定候选套件为 Argon2id v19（64 MiB、3 轮、4 lanes，32 字节密钥）与 AES-256-GCM；wire 标识为 `argon2id-v19-m65536-t3-p4` 和 `aes-256-gcm`。每次加密生成 16 字节随机 salt 和 12 字节随机 nonce，认证标签随密文保存。
- 派生盐为 `nspark.sync.v1` 的 UTF-8 字节、一个零字节和随机 salt 拼接，隔离本地备份等用途。AAD 为按 `Envelope` 声明字段顺序、将 `ciphertext` 置为 `""` 后编码的紧凑 JSON，覆盖全部头字段；wire JSON 的成员顺序和空白不影响认证。
- `NewCipher` 由本地理解的数据模型选择唯一载荷版本，不能照抄远端版本。未知算法/参数/版本在 KDF 前拒绝；口令错误或任何被认证字段被改动不返回部分明文。成功解密仍不代表载荷符合领域 schema，调用方须完整校验后才能合并或应用。
- 口令必须为有效 UTF-8，去除首尾空白后至少 8 个 Unicode 字符，原始输入最多 1024 字节；派生使用原始字节，不裁剪或规范化。明文为 1 字节至 512 KiB，外壳最多 768 KiB。秘密只在密文中，代次标识不得含用户身份或秘密。
- 同包最多运行一个 KDF；排队支持取消，正在执行的固定成本 KDF 只能在前后检查取消，不启动脱离调用方的计算任务。派生密钥切片用完清除，但不保证擦除运行时或密码库的所有副本；并发限制不等于已达到整机内存/延迟指标。

此加密层仅提供密码学原语组合与边界测试，不读写设置、不保存凭据、不联网、不启用同步。代次字段经过认证，但尚无防回滚、远端身份绑定或密钥轮换机制。套件参数仍须安全评审及跨设备、性能验证后定稿；完整同步范围的领域模型、口令轮换/重置流程、凭据配置接线、调度与冲突界面仍待完成。现有本地加密备份也不等于远端同步协议。

`internal/syncpayload` 提供加密前的版本化快照载荷，结构为 `format`、本地固定的 `version` 和按 ID 索引的 `records`；每条记录包含 `tombstone` 与 `fields`。结构 schema 与调用方提供的**本地域 schema** 同时校验，不从远端取得 schema、不加载外部引用。未知成员、重复键、错误类型、无效 JSON 和含字段的墓碑整体拒绝，不返回半份快照。上限为 512 KiB、2048 条记录、每条 128 个字段、名称 256 字节及单字段 JSON 64 KiB；达到上限时失败，不静默截断或清除墓碑。

两份 schema 独立解析并取校验结果交集，领域内的 `#/$defs/...` 保持原来的根。由于当前校验库以 `float64` 判断 JSON 数值类型，载荷和本地 schema 中的数字必须能按 binary64 最短十进制表达往返，不能先舍入再放行原始高精度数值；数值文本最多 128 字符，指数范围为 -400 至 400。高精度数据须由领域模型使用字符串表达，不在复制 schema 时悄悄舍入 `const` / `enum`。

现有设置通过 `settings.SyncPreferencesCodec` 和 `CaptureSyncPreferences` 接入第一份实际领域 schema（v1）：只包含主题、窗口材质、全局快捷键、插件恢复期、自动粘贴时间窗口和插件更新检查。字段删除表示恢复默认，偏好记录本身不能删除；枚举来自现有设置选项，快捷键复用现有校验。捕获仅在图线程读取白名单并生成独立快照，不修改本地设置，不包含匿名统计、安装标识、开机启动、凭据、搜索词或剪贴板正文。v1 对插件清单、自定义指令、别名及秘密整体拒绝，不静默丢弃。

候选 v2 `settings.SyncConfigurationCodec` / `CaptureSyncConfiguration` 将上述偏好与 `internal/syncinventory` 的可移植插件清单组合。每个插件独占 `plugin:<id>` 记录，只包含显示名、严格版本及启用意图；捕获前验证本机 `catalog.Record`，但**不复制安装记录**，不携带目录、事务 ID、包文件名、入口/参数、代码、权限名单或插件数据。完整本机目录相对已应用基线的消失项生成墓碑；旧墓碑保留，明确重新安装才恢复存活记录。卸载与另一设备的修改产生记录级冲突，插件字段的独立变化仍可合并。

v2 与仅偏好的实验 v1 不自动互转；未知版本/数据拒绝。远端清单只是展示及安装意图，不能直接替换本机安装目录、自动下载/执行插件或授予权限。来源和权限跨设备策略、用户确认安装/删除、未安装条目的基线管理、自定义指令、别名及秘密仍需接线与实现；当前也不提供跨设置键的本地提交或自动上传入口，不能当作 FR-11 完整功能。

`internal/synccredential` 提供尚未接入设置页的 Windows 同步访问凭据存储适配器：

- 使用 Windows Credential Manager 的通用凭据，目标名固定为 `NSpark/sync/v1/<随机本地 ID>`；不枚举任何凭据，不把账号、URL、令牌写入用户名等元数据。ID 只接受 26–64 位小写 Base32 字符，调用方必须使用 `NewID` 生成的随机值或其本地持久化副本，不能用账号、URL 或令牌代替；格式校验本身不能证明 ID 的来源或随机性。只读写指定的单条凭据，删除不存在的条目视为成功。
- 采用 `CRED_PERSIST_LOCAL_MACHINE`：在**同一用户、同一机器**的后续登录会话间保存，不使用企业漫游持久化；它不意味着其他 Windows 用户可访问，也不隔离同一用户下的其他程序。语义与 2560 字节上限依据 [Microsoft CREDENTIALW 文档](https://learn.microsoft.com/en-us/windows/win32/api/wincred/ns-wincred-credentialw)。
- 输入验证失败不会访问系统凭据服务；读取返回独立的秘密切片，调用方用完应清除。错误只返回固定分类，不带目标名、账号或秘密。原生读缓冲在复制后清除并释放，写入使用临时副本；这些清理不保证擦除 Windows 或 Go 运行时的所有副本。
- 不写普通配置文件，不保存同步口令，不联网；其他平台明确返回不支持，不回退到明文文件。原生调用不能中途取消，后续 UI 接线须在有生命周期管理的后台任务执行。

Windows 原生集成用例只创建事先确认不存在的随机测试条目，覆盖二进制秘密、上限、更新、跨进程读取、无效替换保旧及指定条目删除，并在结束时清理这些条目：`go test -mod=readonly -tags integration ./internal/synccredential`。普通测试不访问系统凭据管理器。凭据配置 UI、同步任务中的获取/删除和口令轮换仍未接入，不能据此宣称完整同步已实现。

`internal/syncflow` 将本地域 codec、候选加密套件、三方合并与远端条件写入接成一次性计划：只有 `Enabled` 明确为 true 且本地快照验证通过才读远端；首次创建绑定不存在条件，已有对象绑定读取时的 ETag/blob SHA。口令错误不产生上传；两个设备之间的字段增量会合并，同一字段的改动/删除冲突必须全部由用户选择后才可提交。远端版本改变、对象丢失、代次不符、取消或服务端结果不确定时不会覆盖本地输入，也不在原计划上自动重试；写入错误要求宿主重新读取与核对。

计划冻结共同基线与预览数据，并保留一份有大小上限的远端加密外壳，用于提交前再次验证口令；写入完成或结果不确定后释放这份密文并消费计划。`syncflow.Client.Prepare` / `Plan.Commit` 不修改设置或本地基线，不能独自构成产品同步功能。应用层仍需管理用户启用与目标凭据、显式选择数据范围、恢复/提交记录、跨设置键失败恢复、成功后应用新基线、编辑期间并发变更、后台任务生命周期、用户冲突 diff，以及忘记口令/轮换流程。GitHub 与真实 WebDAV 服务兼容性也仍须在目标账户/服务验收，测试服务器不替代实机与真实服务验证。

带 `integration` 标签的 WebDAV 流程测试使用本地 TLS 服务器和临时自制对象，覆盖加密创建、两个客户端的 ETag 冲突、重读后无冲突字段合并、口令不出现在请求体及远端字节均为密文：`go test -mod=readonly -tags integration ./internal/syncflow`。它不访问真实账户或公网同步服务。

`internal/syncjournal` 提供尚未接入同步流程的 Windows 本地恢复记录：宿主为每个随机 profile 指定独占目录，写远端前 `Stage` 保存提交前快照和候选密文，收到远端确认后 `Confirm` 记录版本；只有宿主确认本地应用并持久化成功后才能 `Complete` 推进已应用基线。待恢复记录禁止覆盖，本地随机 revision 防止旧任务提交；返回状态拥有独立字节副本。文件只接受完整 envelope，代次与 schema 必须一致，但此处不认证密文，恢复方仍须验证口令、领域载荷和目标，不能把记录中的版本当成远端证明。

日志使用 Windows 进程锁、限定根目录、受限读取和同目录临时文件写入、`Sync` 后替换；拒绝末级符号链接/reparse point 和非普通记录文件，失败不回退明文。替换报错可能仍已生效，必须重新 `Load` 核对，不能假设原文件不变。不承诺断电一致性、同用户恶意程序隔离、跨设置键或远端事务；其他平台明确返回不支持。`go test -mod=readonly -tags integration ./internal/syncjournal` 在临时目录验证跨进程互斥、释放及真实候选密文的关闭重开，普通测试覆盖 CAS、状态转移、损坏拒绝、替换故障和输出隔离。当前 Windows 缺少创建符号链接权限，三个实际链接用例跳过；竞态检测、断电/强杀、恢复界面及本地应用接线未验证或实现。

## 测试

```powershell
go test ./...
go vet ./...
```

真实 TSX 编译、开发者 CLI 链路与 Windows 安装文件系统测试使用 `integration` 标签。下面这组命令以无头方式运行；应用运行用例会执行测试内自制的插件夹具代码，不读取或运行真实用户包：

```powershell
go test -mod=readonly -tags integration ./internal/plugin/project ./internal/plugin/install ./internal/plugin/installflow ./internal/app ./cmd/nspark-dev
go vet -mod=readonly -tags integration ./internal/plugin/project ./internal/plugin/install ./internal/plugin/installflow ./internal/app ./cmd/nspark-dev
```

`go test` 中的常规 UI 用例使用 `nsgotest` 无头运行。在 Windows 上使用已安装的 NSGo 0.5.0 CLI，顺序运行启动器、应用面板和设置正文测试，可验证原生输入、实时窗口尺寸、工作区边界和关闭行为：

```powershell
nsgo test -target windows ./internal/launcher
nsgo test -target windows -run 'TestNativeLauncher|TestNativePluginRunner|TestNativeSettingsPanel|TestLauncherOpensHostSettings|TestLauncherSettingsEscape|TestLauncherKeyBinding|TestLauncherHotkey|TestSettingsSingleton|TestSettingsDetach|TestNativeDetachedSettings|TestPluginInstall|TestPluginSearch|TestPluginEnabled' ./internal/app
nsgo test -target windows ./internal/settings
```

官方 CLI 为每个顶层测试启动独立进程。应用面板测试的多个交互阶段共用同一个宿主，避免在同进程重复创建实际应用、让不同窗口线程共享 Windows 绘制设备。文件选择器 hook 用例只在无头模式运行，不替代系统文件选择器实测。`TestNativePluginRunnerRecoversAcrossRealHide` 用真实原生窗口的隐藏与显示验证恢复期内保留同一会话、期限届满后关闭；NSGo 测试时钟需显式推进，不等同于真实系统前台切换、墙钟时长或多显示器验收。

真实 TSX 插件 UI 与诊断预览的原生用例需合并 `integration` 标签运行；TSX 测试执行文件内自制的插件入口，不读取或运行真实用户包：

```powershell
$previousGoFlags = $env:GOFLAGS
try {
    $env:GOFLAGS = "$previousGoFlags -mod=readonly -tags=integration".Trim()
    nsgo test -target windows -run 'TestPluginRunnerRunsInstalledUIBundle|TestPluginRunnerUIStateSurvivesNativeHideRestore' ./internal/app
    nsgo test -target windows -run '^TestNativeDiagnosticsPreviewInteraction$' ./internal/settings
} finally {
    $env:GOFLAGS = $previousGoFlags
}
```

`TestPluginRunnerUIStateSurvivesNativeHideRestore` 验证真实 TSX 会话在面板隐藏后经托盘/再次启动的 `Focus` 路径及快捷键的 `Toggle` 路径恢复时保留同一页面状态，也验证同应用另一原生窗口取得前台导致失焦隐藏后恢复同一会话；恢复期届满后重新打开为新会话。测试时钟仍需显式推进，不覆盖外部应用切换、真实墙钟时长、DPI 或多屏场景。

内部运行会话另有受控 TSX 测试，**会执行测试文件内自制的代码**，不读取或运行真实用户包。它们使用临时 Store，在无头模式验证合同，并可经官方 CLI 验证原生视图、错误、加载取消与关闭：

```powershell
go test -mod=readonly -tags integration ./internal/plugin/runtime
go vet -mod=readonly -tags integration ./internal/plugin/runtime
$previousGoFlags = $env:GOFLAGS
try {
    $env:GOFLAGS = "$previousGoFlags -mod=readonly -tags=integration".Trim()
    nsgo test -target windows -run '^TestSession' ./internal/plugin/runtime
} finally {
    $env:GOFLAGS = $previousGoFlags
}
```

如已有 `-tags`，应将 `integration` 合并到原标签中而不是用重复选项覆盖。该测试路径不是正式应用中的运行命令，也不证明 WebView、媒体资源或日志隔离已经完成。

快捷键另有 Windows 原生集成测试，以仓库自制的短命辅助进程占用、探测并释放测试组合，不关闭其他应用或读取实际用户配置：

```powershell
$previousGoFlags = $env:GOFLAGS
try {
    $env:GOFLAGS = "$previousGoFlags -mod=readonly -tags=integration".Trim()
    nsgo test -target windows -run '^TestNativeLauncherHotkeyExternalConflictAndReplacement$' ./internal/app
} finally {
    $env:GOFLAGS = $previousGoFlags
}
```

普通 `go test -tags integration` 会跳过这个需要原生后端的用例；测试组合若已有第三方占用也会明确跳过。该用例验证真实系统注册、冲突后恢复、成功替换及组合释放，不模拟物理按键；设置录入的原生用例验证控件 KeyDown/KeyUp 与取消路径，不代表第三方截获、完整重启落盘或多屏/DPI 验收。

另有 `TestNativeHotkeyRecordingWindowFocusLoss` 验证同应用两窗口实际换焦：候选按住时的合成释放不能提交，尚未按键或仅按住修饰键时也会取消并归还暂停责任。运行前需允许本次测试窗口切换键盘焦点；只操作测试自己创建的窗口，不强制激活其他应用：

```powershell
$previousGoFlags = $env:GOFLAGS
$previousForeground = $env:NSPARK_TEST_FOREGROUND
try {
    $env:GOFLAGS = "$previousGoFlags -mod=readonly -tags=integration".Trim()
    $env:NSPARK_TEST_FOREGROUND = '1'
    nsgo test -target windows -run '^TestNativeHotkeyRecordingWindowFocusLoss$' ./internal/settings
} finally {
    $env:GOFLAGS = $previousGoFlags
    $env:NSPARK_TEST_FOREGROUND = $previousForeground
}
```

该用例使用本线程 Win32 键盘焦点，不以非激活面板是否成为全局前台窗口作断言；原生测试的应用定时器仍由手动时钟推进。

2026-12-08 的隔离正式应用验收已目视核对通用设置页、录入后的 `Ctrl+Alt+K` 状态及进程重启后的恢复页面；本次数据目录中的 KV 文件保存了该组合，重启后平台注册状态仍为 `Registered`。录入使用 NSGo 本机自动化，不代表物理系统热键唤起、即时同步落盘、任意异常退出恢复或多屏/DPI 验收。

2026-12-12 重跑 Windows 原生插件安装与管理视觉回归：`TestPluginInstallPreviewRiskAndConfirm` 的风险确认和安装完成截图，以及 `TestPluginEnabledInstallDetailAndPersistence` 的插件详情和启用菜单截图，均已显示对应视图，与同次节点断言一致；已逐张目视检查。测试使用当前测试创建的本地插件包和隔离 Store，不执行真实用户插件，也不代表完整安装路径、任务栏、DPI/多屏或磁盘故障验收。

真实失焦用例需要 Windows 允许测试窗口取得前台，不适用于仅能注入控件输入的环境。在可切换前台的桌面设置 `$env:NSPARK_TEST_FOREGROUND = '1'` 后，可单独运行 `TestNativeLauncherBlurClearsQuery`。`demo/` 不参与正式应用构建和测试。

2026-12-07 的隔离正式应用实机验收已验证三种顶栏的系统鼠标拖动、真实失焦后系统 `Alt+Space` 恢复原点、连续两次系统选择器导入不同自制包，以及独立设置的选择器路由与未提交暂存清理。只使用全新数据根和自制小包，未读取真实插件安装根或执行 bundle。

后续隔离实机运行已复现用户报告的具体路径：同一搜索 Input 隐藏再唤起后，真实中文候选提交未立即触发搜索；追加空格才出现结果；打开设置再返回、重建 Input 后恢复正常。组合阶段也曾出现拼音与提示词重叠，不能沿用较早路径未复现的结论。

当前针对 NSGo 0.5.0 的 retained RichEdit 采用应用侧兼容处理：隐藏时卸载搜索 Input，再显示时重新挂载并自动聚焦；不重建最近使用或设置正文，也不注入空格/删除键。

- 原生编辑值与已发布搜索词分离：受控 Input 同步跟随 `OnChange`，搜索合并到下一显示帧；组合通知取消待发布搜索，组合期间保留原查询并清空 placeholder，最终文本只取自 `OnChange`。这用于处理 Windows 先发编辑、后发组合通知的顺序，不从拼音猜测中文。
- 导航或 Enter 早于显示帧时先同步当前非组合查询，不能打开旧结果。主题或显示环境重建会保留普通编辑，并由新的 Input Scope 继续发布；隐藏、正文切换和销毁仍会取消旧 Scope 的回调。
- 无头模拟事件覆盖组合开始/结束顺序、取消、隐藏恢复、环境重建和快速提交；Windows 原生 `Compose`/`Commit` 回归覆盖控件的 IMM 路径。后者不是物理输入法候选按键验收，**不代表 NSGo 后端漏通知根因已修复或真实中文输入全面验收通过**。最新实机驱动在 `SendInput` 处被 Windows 返回 `Access is denied`，尚未取得修正后的真实候选提交通过证据。

本轮未更改 NSGo 缓存或升级依赖。窗口显示前登记锚点的命令时序、原生最终位置与尺寸分别验证；严格首帧位置仍缺可靠事件证据。系统托盘、真实失焦、多屏/DPI 切换和其他输入法候选路径仍需实机核验。
