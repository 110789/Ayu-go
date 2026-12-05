# Ayu-go

带内嵌 Go 守护进程的 Android 服务管理 App：在手机上管理常驻服务、脚本与定时任务。

当前版本：App 1.0.169 / 守护进程 2.1.45。

## 需要什么

- Android 8.0 及以上（minSdk 26），arm64。
- Root 权限：守护进程用 root 拉起和管理服务，定时任务的唤醒闹钟也需要 root。

## 功能

### 服务管理

- 添加服务：程序、脚本、应用三种类型，可填程序路径、参数、工作目录、环境变量、启动命令、停止命令、面板地址、图标、匹配特征。
- 启动、停止、重启；自启开关；自动重启（崩溃后按退避策略重拉，可设最大重启次数与稳定判定时间）。
- 启动延迟、停止信号与超时，逐项可调。
- 自定义启动/停止命令：填了启动命令就按命令跑，不用程序路径；停止时先跑停止命令，进程还在再按信号杀。
- 匹配特征：启动后就退出的程序（启动命令、应用类型）填一个命令行特征，守护进程靠它认领已经在跑的进程。
- 自定义图标：91 个内置图标，另有 sing-box、mihomo、AdGuard、Sub-Store、magpie 五个官方 logo；图标选择器按类别分组显示，定时任务也可以选图标。
- 服务卡片：名称、开关、运行时间、PID、内存、运行状态；点卡片展开日志、调参、面板、重启、编辑、删除。长按服务图标上下拖动排序，松手保存；过滤状态下拖动只动看得见的服务。
- 日志：每个服务可以单独指定日志目录或完整 .log 文件路径（以 .log 结尾就按完整文件用），不填就按统一规则存放；只有勾了“保存运行日志”才写日志，没勾的不写；日志页有清理按钮，服务跑着也能清空。
- 顶部状态卡：守护进程的 PID 与内存、运行中/未运行；点运行中只看运行中的服务，点未运行只看已停止的服务。

### 守护进程

- 内嵌 Go 守护进程（`app/src/main/assets/Ayu-go`），App 启动时自动拉起，升级后新版自动接管正在运行的服务，开机二进制跟着升级，不用拨开机自启开关。
- 打开 App 先显示上次的状态，后台静默连接守护进程，连上再刷新；第一次打开没有缓存时正常走连接流程。
- 监督服务：崩溃自动重启，达到重启上限停手并通知；定时任务到点执行。
- 配置、日志、运行状态分开存放；换目录与重新加载配置都在设置页操作。

### 定时任务

- 五种触发：`daily@08:30`、`week@1,3,5@09:00`、`month@1@09:00`、`every@6h`、`boot@3m`（开机后延迟）。
- 任务命令走 shell，可填工作目录与超时；启用/停用、手动执行、删除。
- 到点用内核唤醒闹钟执行，息屏也能跑；后台监督间隔默认 60 秒，可在 10–3600 秒之间调整。

### 服务面板

- 服务填了面板地址，卡片上会出现 UI 按钮，点开用 WebView 打开该服务自带的网页面板。
- 只填端口会自动拼成 `http://127.0.0.1:端口`；只填数字也一样；不带协议头的地址自动补 `http://`。
- 面板不点开时零开销，退出即销毁。

### 通知

- 服务崩溃、恢复、达到重启上限、任务执行失败时发通知。
- 需要授予通知权限；点通知回到主界面。

### 设置

- 守护进程卡：运行状态、管理目录、配置文件名、守护进程开关、重新加载配置。
- 开机自启：开机后自动拉起守护进程，服务随之启动。
- 配置目录：查看、自动探测、切换到指定目录；后台监督间隔 10–3600 秒。

### 外观

- 深色模式跟随系统；浅色底很浅的灰，深色卡片深灰。

## 使用方法

### 安装

- 直接安装 APK，可覆盖安装（同签名）。
- 首次打开授予 root 权限；授予通知权限后才能收到提醒。

### 添加服务

- 点右下角 +，填名称、标识、程序路径、参数等，保存即可。
- 类型：
  - 程序：二进制程序直接运行。
  - 脚本：`.sh` / `.py` / `.js` 自动找解释器启动，不用自己填解释器路径。
  - 应用：经 shell 启动，例如启动命令填 `monkey -p 包名 -c android.intent.category.LAUNCHER 1`，停止命令填 `am force-stop 包名`。
- 自启：守护进程启动时自动拉起该服务。
- 守护（自动重启）：服务崩溃后自动重拉；手动停止的服务不会自动拉起。
- 面板地址：有网页面板的服务填端口或地址，卡片上就会出现 UI 按钮。

### 定时任务

- 定时任务页点 +，填名称、触发、命令、工作目录、超时。
- 触发写法：`daily@08:30`、`week@1,3,5@09:00`、`month@1@09:00`、`every@6h`、`boot@3m`。

### 守护进程常用命令

在 Termux 里，对着守护进程二进制跑（`./Ayu-go` 是指守护进程二进制本身）：

```sh
./Ayu-go version                  # 查看版本
./Ayu-go status                   # 查看所有服务状态
./Ayu-go up                       # 拉起守护进程
./Ayu-go quit                     # 关闭守护进程（受管服务保持运行）
./Ayu-go start <标识>             # 启动指定服务
./Ayu-go stop <标识>              # 停止指定服务
./Ayu-go restart <标识>           # 重启指定服务
./Ayu-go startall                 # 按添加顺序全部启动
./Ayu-go stopall                  # 反序全部停止
./Ayu-go auto <标识> on|off       # 设置服务自启
./Ayu-go svc add -id X -exe /绝对路径 [-name N] [-args "..."] [-dir D]
              [-port P] [-url U] [-auto] [-restart=false] [-log=false]
              [-start-cmd "..."] [-stop-cmd "..."]
./Ayu-go svc tune <标识> [-restart=false] [-max N] [-backoff-max S] [-stable S]
              [-stop-timeout S] [-stop-signal TERM|INT|HUP|QUIT]
              [-start-delay S] [-env KEY=VALUE ...]
./Ayu-go svc del|hide|show <标识>  # 删除登记 / 隐藏 / 恢复
./Ayu-go task list
./Ayu-go task add -id X -when daily@08:30 -cmd "..." [-name N] [-dir D] [-timeout 1800]
./Ayu-go task on|off|del|run <标识>
./Ayu-go task interval [秒]        # 查看 / 设置后台检查间隔
./Ayu-go config-reload            # 重新读取配置
./Ayu-go storage                  # 查看配置和日志文件路径
./Ayu-go storage set <目录>        # 把配置和日志一起存放到指定目录
```

- `--dir /目录` 指定配置与日志目录；不指定时首次询问，之后复用上次的目录。
- `quit` 只关守护进程，受管服务保持运行；再进 App 或跑 `up` 会接管回来。

## 编译

### App（不用 Gradle）

- 需要 Android SDK（`platforms/android-34`、`build-tools/34.0.0`）与 JDK 17。
- 跑根目录的 `./build.sh`：aapt2 编资源 → 链接 → javac → d8 生成 dex → 对齐签名，输出 `~/workspace/ayu-native-app/out/Ayu-go-native.apk`。签名用 `~/workspace/ayu-native-app/debug.keystore`（没有会自动生成）。
- `build.sh` 打包前会校验 `app/src/main/assets/Ayu-go` 与 `~/workspace/ayu-native-app/Ayu-go-arm64` 的 SHA256 一致，不一致直接退出，不会把旧守护进程打进新包。

### 守护进程（Go）

- Go 1.21 或更新版本，只用标准库。
- 在 `src-pure/ayu` 下跑 `make build`（默认 `GOOS=linux`）；编 Android arm64：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o Ayu-go-arm64 ./cmd/ayu
```

- 改了 Go 源码后：重编 → 把新二进制 cp 到 `~/workspace/ayu-native-app/Ayu-go-arm64` 与 `app/src/main/assets/Ayu-go` → 再跑 `build.sh`；Go 的 `var version` 与 Java 的 `DaemonManager.VERSION` 要一起升。
- 测试：`go test ./...`、`go vet ./...`。

### 目录结构

```text
app/src/main/java/...        App 源码（Java）
app/src/main/res/            资源与布局
app/src/main/assets/Ayu-go   内嵌守护进程二进制（arm64）
src-pure/ayu/                守护进程源码（Go，只用标准库）
src-pure/ayu/cmd/ayu/        守护进程入口与命令
build.sh                     本地打包脚本
build-ci.sh                  CI 打包脚本（.github/workflows/build.yml 调用）
```

### CI

- 推送到 main/master 自动编 APK（`.github/workflows/build.yml`），产物是 `Ayu-go-native.apk`。
- CI 默认用新生成的签名编包，不能覆盖安装本地 debug 签名的版本；要用同一签名，在仓库设置里加 `KEYSTORE_BASE64`、`KEYSTORE_PASSWORD`、`KEY_ALIAS` 三个 secrets。
