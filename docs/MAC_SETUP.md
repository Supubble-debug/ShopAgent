# Mac 本地运行指南

本机采用 Apple Silicon 原生程序运行 Go 后端、React 后台、MySQL、Nacos 和 MinIO。适合 16GB 内存的本地开发及后台演示。AI 模型通过云端 API 调用，无需在电脑上加载大模型。

## 日常使用

在 Finder 打开项目目录 `/Applications/Supubble/ShopAgent`：

- 双击 **启动项目.command**：启动服务并打开后台。
- 双击 **停止项目.command**：关闭本项目服务，数据库和配置会保留。
- 电脑重启后重新双击启动即可；没有设置开机自启。
- 首次启动自动导入仓库附带的商品、SKU 和知识资料，后续启动保留已有数据。

后台地址：[http://localhost:5173](http://localhost:5173)。

| 角色 | 账号 | 密码 |
| --- | --- | --- |
| 管理员 | admin | admin123456 |
| 商家 | merchant | merchant123456 |
| 普通用户 | user | user123456 |

Web 主要是管理员和商家后台。完整用户端聊天界面在 `android-native/`，可通过终端验证用户 API，也可按下文使用安卓真机；无需安装 Android Studio 或模拟器。

### 不安装安卓，体验普通用户聊天

在终端执行以下命令，入口会自动登录本地 `user` 演示账号：

```bash
cd /Applications/Supubble/ShopAgent
.local/tools/node/bin/node scripts/chat-user.mjs
```

直接输入问题并回车，例如“推荐一双适合日常通勤的运动鞋”，回复会流式显示商品名称、价格及商品 ID。继续提问会使用同一个会话。可以说“把商品 ID 为刚才显示的 ID 的商品加入购物车”（将 ID 换成实际值），再输入 `/cart` 查看实际购物车。

命令 `/products 关键词` 浏览商品，`/add 商品ID [数量]` 模拟商品卡片加购并显示适用优惠；`/claim 券ID` 明确领券，`/mycoupons` 查看持券状态，`/discount` 查看试算；`/orders` 查看订单原价、优惠与应付。`/checkout`、`/pay 订单ID`、`/cancel 订单ID` 交给 Agent 执行。`/new` 开始新会话，`/help` 查看说明，`/exit` 退出。终端优惠验收详见 [验收说明](TERMINAL_COUPON_ACCEPTANCE.md)。每轮结束显示 `run_id`，可在管理员后台的“调试观测”中查询。该入口直接调用用户 API；聊天消耗已配置模型的额度，加购、下单指令会修改演示账号的数据。

只检查登录、购物车和优惠查询连接、不调用模型或订单过期清理时，在启动命令后追加 `--check`。后端地址可通过 `API_BASE_URL` 指定，账号可通过 `SHOP_CHAT_USERNAME`、`SHOP_CHAT_PASSWORD` 指定；无需在此处填写模型 API Key。

也可以打开 macOS“终端”，执行：

```bash
cd /Applications/Supubble/ShopAgent
bash scripts/dev.sh start
bash scripts/dev.sh status
bash scripts/dev.sh stop
```

`status` 会显示各进程及当前内存占用。启动和停止可以重复执行。启动时若端口被其他程序占用，脚本会提示，不会自动结束其他程序。

## 安卓真机（USB，低内存方案）

客户端在手机上运行，电脑继续运行上述后端。USB 反向端口转发让手机使用 `http://127.0.0.1:8080/api/v1` 访问电脑后端，无需让后端监听局域网地址，也无需手机与电脑连接同一 Wi-Fi。

首次准备工具并构建本机专用 Debug APK：

```bash
cd /Applications/Supubble/ShopAgent
bash scripts/setup-android-mac.sh
bash scripts/android-device.sh build
```

工具全部保存在 `.local/`，包含完整 JDK 17、Android 命令行 SDK、API 35、Build Tools 35 和 ADB。ADB 会使用用户的标准 `~/.android/` 目录保存 USB 调试密钥。安装过程接受 Android SDK 许可，记录在 `.local/logs/android-sdk-licenses.log`。Gradle 使用项目内缓存，构建最多两个 worker、Java 堆上限 1GB，并在构建完成后退出本次 Gradle daemon；这些限制不代表整个构建进程的硬内存上限。

APK 输出：`android-native/app/build/outputs/apk/debug/app-debug.apk`。此脚本通过 `shopApiBase` 构建参数指定本机地址，不改变 Release 包的默认后端地址。

有安卓手机后：

1. 用支持数据传输的 USB 线连接手机与 Mac，开启手机的“开发者选项 → USB 调试”，在手机弹窗中允许此电脑。
2. 执行以下命令启动后端、安装 APK 并打开客户端：

```bash
bash scripts/dev.sh start
bash scripts/android-device.sh install
```

3. 使用 `user / user123456` 登录，体验聊天、商品和购物车。若手机上已有旧版本且保存过远端地址，在登录页“测试后端”中改为 `http://127.0.0.1:8080/api/v1` 并保存。

`install` 会使用 `adb install -r` 尝试保留已有客户端数据；若手机上旧包签名不同，安装会报错，需要先决定是否备份并卸载旧包，不会自动删除手机数据。手机需 Android 7.0 或更新版本。

拔插 USB 或手机重启后，重新执行 `bash scripts/android-device.sh connect` 恢复转发。多个设备连接时，使用 `ANDROID_SERIAL=设备序列号 bash scripts/android-device.sh install` 指定目标。

查看连接与后端状态：`bash scripts/android-device.sh status`。暂时没有手机时仍可构建 APK，但不能验证手机客户端界面与完整交互。

停止手机上的客户端并移除转发：

```bash
bash scripts/android-device.sh stop
```

需要释放电脑后端资源时，再执行 `bash scripts/dev.sh stop`。仅安装在手机里的 APK 不占电脑运行内存。

下载需要代理时，可为安装命令临时设置 `HTTPS_PROXY`；Java 工具可通过 `JAVA_TOOL_OPTIONS` 设置代理参数，无需修改系统代理或全局 Java 配置。

## 环境放在哪里

所有新安装的工具和运行数据都在本项目下，没有安装 Homebrew、Docker、完整 Xcode，也没有改动终端的全局配置。

| 位置 | 内容 |
| --- | --- |
| `.local/tools/` | Go 1.27.3、Node.js 24.22.1 LTS、MySQL 8.4.13、Java 17、Nacos 2.3.2、MinIO 2025-04-22 和后端可执行文件 |
| `.local/data/mysql/` | 数据库，包括账号、商品、订单、聊天及 Prompt |
| `.local/data/nacos/` | 后台应用配置，使用 Nacos 内嵌数据库持久化 |
| `.local/data/minio/` | 上传的文件 |
| `.local/logs/` | 各服务日志 |
| `.local/cache/` | npm、Go 依赖和编译缓存 |
| `.local/downloads/` | 官方安装包及版本信息 |
| `.env.local` | 本机后端配置及随机生成的本地凭据 |
| `.local/mysql-client.cnf` | MySQL 本机管理员凭据，仅当前用户可读写 |
| `frontend/node_modules/` | 锁定版本的前端依赖 |

`.local/`、`.env.local` 和依赖目录都已被 Git 忽略。**不要删除 `.local/data/`，它包含你的本地数据。**

开发工具通常不需要放进“应用程序”目录。本次沿用项目现有位置以避免移动文件；将来新项目可以放在自己的 `~/Developer/` 下。若要移动当前项目，先停止服务并处理本地数据路径，不能直接在运行中移动目录。

## 16GB 内存配置

- 基础模式不使用 Docker 虚拟机，不启用 Milvus 和 etcd，商品检索使用 MySQL 关键词方案。可选的 Milvus Lite 本地文本向量方案及内存实测见 [本地向量指南](LOCAL_VECTOR_MEMORY.md)。
- 后端代码未使用 Redis，本地不启动 Redis。
- MySQL 缓冲池 128MB、最多 30 个连接，关闭 performance schema 和 MySQL X 协议。
- Nacos Java 堆上限 256MB，限制直接内存、线程栈和可见 CPU 数。
- Go 服务使用 384MiB 软内存目标；MinIO 使用 256MiB 软内存目标；Node.js JavaScript 堆上限 512MB。
- Go 编译最多并行 4 个任务。

上述堆上限和软目标不是整个进程的硬内存限制；实际占用以 `status` 为准。空闲时可停止项目释放资源。后续需要 Android 模拟器或 Milvus 时，再按实际剩余内存单独配置。

本机首次运行时，五个主进程 RSS 合计约 1GB，系统未使用交换空间；浏览器、编译和导入数据时的开销另计。

## AI 和多模态的边界

没有提供云服务密钥时，导购接口采用项目自带的本地规则回答。它可以验证会话和响应链路，不能证明真实大模型效果。

需要真实 AI 时，管理员登录后，在配置页面设置 `ai.qwen.api_key`，并检查供应商、模型名称和模型调用权限。已有 Nacos 配置时，在后台保存；仅修改 `.env.local` 不会覆盖 Nacos 已保存的值。密钥不要提交到 Git。

基础模式关闭 `vector.enabled` 和 `BOOTSTRAP_VECTOR_INDEX`。启用本地文本向量时，启动脚本会启动 Milvus Lite、初始化文本索引，并保持图片向量初始化关闭；仅修改 Nacos 的开关还不足以接通完整链路。操作与数据外发范围见 [本地向量指南](LOCAL_VECTOR_MEMORY.md)。图片上传与鉴权下载可以独立使用。在线 ASR/TTS 还需要相应服务商的密钥。

## 开发、验证和重新安装

修改后端源码后，先停止、构建，再启动：

```bash
cd /Applications/Supubble/ShopAgent
bash scripts/dev.sh stop
bash scripts/dev.sh build
bash scripts/dev.sh start
```

前端开发服务器支持热更新。要在当前终端使用项目内的 `go`、`node`、`npm`，执行：

```bash
source scripts/local-env.sh
go version
node --version
go -C backend test -p 4 ./...
node scripts/smoke-test.mjs
```

验收脚本通过前端代理验证登录、商品、配置持久化、临时用户加购下单并取消、文件上传下载和导购 SSE；结束后注销临时账号。会保留少量验收记录及一张测试图片。

若需要重新安装工具，执行 `bash scripts/setup-mac.sh`。安装脚本从官方来源下载固定版本并校验，保留已有 `.env.local` 和数据库，不需要 `sudo`。首次下载需要网络；如果终端需要使用已有代理，可只为这次命令设置 `HTTPS_PROXY`，不必更改系统设置。

接口故障时先执行 `bash scripts/dev.sh status`，再查看 `.local/logs/api.log` 和 `.local/logs/launcher.log`；数据库错误见 `.local/logs/mysql-error.log`。后台、后端、MySQL 和 MinIO 绑定本机回环地址，手机连接需要另行配置。项目固定版本 Nacos 的两个辅助 gRPC 端口 9848/9849 沿用其默认监听方式，勿用于公网部署。
