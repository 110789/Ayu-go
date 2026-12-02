# Ayu-go 守护进程

Android / Linux 上的通用服务、脚本与定时任务管理器。只用 Go 标准库，提供守护进程、命令行与终端界面。

当前版本：2.1.29。

## 功能

- 服务：三种登记——二进制程序、脚本（`.sh` / `.py` / `.js`，自动发现解释器）、应用（经 shell 启动的脚本）。启动、停止、重启；自启开关；自动重启（退避、最大重启次数、稳定判定）；启动延迟、停止信号与超时、环境变量。
- 自定义启动/停止命令：填了启动命令就按命令跑，不用程序路径；停止时先跑停止命令，进程还在再按信号杀。
- 定时任务：`daily` / `week` / `month` / `every` / `boot` 五种触发；命令走 shell，可填工作目录与超时；到点用内核唤醒闹钟执行，息屏也能跑，任务执行全程持有内核唤醒锁。
- 监督：事件驱动——直接启动的子进程用 Wait 退出通知，接管的存活 PID 用 pidfd/epoll 退出事件；设备内核不支持 pidfd 时退回间隔检查并明确显示。
- 管理器重启后接管正在运行的服务，不会主动停止受管服务；`quit` 只关守护进程，服务保持运行。
- 通知：服务崩溃、恢复、达到重启上限、任务失败时，通过显式广播发给 App，由 App 发通知。
- 数据目录：首次询问或用 `--dir` 指定；配置、日志、运行状态分类存放；支持换目录与重新加载配置。

## 使用

### Android ARM64

工作目录中的 `Ayu-go` 为 Android ARM64 二进制。将其放到允许执行文件的目录后运行：

```sh
chmod 755 ./Ayu-go
./Ayu-go version
./Ayu-go
```

第一次直接启动会先询问配置与日志共同目录，未填写前不创建数据目录。也可使用 `./Ayu-go --dir /自己选择的目录` 明确指定。程序不会从 HOME、XDG、系统临时目录或二进制位置猜测存放目录。首次选择后，会在二进制旁写入仅含目录位置的 `<文件名>.last-dir.<UID>.json`；之后无参数启动直接复用。升级首次若已有同用户同程序的守护进程，优先发现并复用其目录。记录按用户隔离，不从 HOME 猜测；显式 `--dir` 仍可选择其他实例。

主菜单：

```text
1  添加服务              2  服务列表
3  全部状态              4  自启设置
5  全部启动              6  全部停止
7  定时任务              8  更换配置目录
k  关闭守护进程（服务保持运行）
0  退出
```

首页仅列正在运行且未隐藏的服务；停止的服务仍在「2 服务列表」与「3 全部状态」，不会删除登记。首页统计显示总服务数与运行数。

### 添加自己的程序

```sh
./Ayu-go --dir /自己选择的目录 svc add -id server -name '我的服务' -exe /绝对路径/server -args '--port 8080' -port 8080
./Ayu-go --dir /自己选择的目录 start server
./Ayu-go --dir /自己选择的目录 status
./Ayu-go --dir /自己选择的目录 stop server
./Ayu-go --dir /自己选择的目录 svc del server
```

脚本（`.sh` / `.py` / `.js`）可直接填写绝对路径，Ayu 自动找解释器启动；也可以填写解释器路径、把脚本路径放进参数。添加服务时按文件自动识别：普通可执行文件直接运行；脚本启动时按首行 `#!`、PATH、PREFIX 与脚本所在安装目录发现解释器，不需要自己填解释器路径，也不需要脚本有执行权限或 shebang。长期运行的服务使用前台模式；脚本以 `exec` 启动核心，Ayu 直接跟踪返回的 PID。

```sh
./Ayu-go --dir /自己选择的目录 svc add -id script -exe /绝对路径/python3 -args '"/我的目录/main.py" --port 9000' -dir '/我的目录'
./Ayu-go --dir /自己选择的目录 svc tune script -env KEY=VALUE -restart=true -max 8
./Ayu-go --dir /自己选择的目录 auto script on
./Ayu-go --dir /自己选择的目录 startall
./Ayu-go --dir /自己选择的目录 stopall
```

所有程序均通过相同的服务添加流程管理，不附带被管理程序，也不替使用者填写服务专用启动参数。设置了 `-url` 或 `-port` 的服务，可从其详情页打开网页。守护设置还包括重启退避、稳定运行时间、停止信号、停止超时和启动延迟。

服务详情的守护设置分项修改自动重启开关、重启策略、停止策略、自启延迟与环境变量，每项保存立即生效。手动停止不自动拉起；开启自动重启不等于立即启动已手动停止的服务。达到上限后可用清零计数并立即重启恢复。环境变量只影响下次启动。

### 自选总目录，分类保存

程序没有预设数据目录；首次询问或使用 `--dir /自己的目录` 明确选择。总目录内分开保存配置、日志和运行状态：

```text
/自己选择的目录/
├── 配置/
│   └── ayu.json
├── 日志/
│   ├── 管理器/
│   │   ├── daemon.log
│   │   ├── daemon.out
│   │   └── boot.log
│   ├── 服务/
│   │   └── 服务标识.log
│   └── 任务/
│       └── 任务标识.log
└── 运行状态/
    ├── storage.json
    ├── state.json
    └── ayud.lock
```

首页标题为 `Ayu面板`，`配置文件` 显示实际文件路径。主菜单 **8 → 更换配置目录** 显示四项路径；**1 更换目录**、**2 查看分类文件**。日志与状态跟随所选总目录，不需要分别设置。

```sh
./Ayu-go --dir /自己的总目录 storage
./Ayu-go --dir /自己的总目录 storage set /新的总目录
```

界面根据终端宽度调整单/双列菜单、服务列宽与长路径换行。服务添加默认标识去重，避免覆盖已有登记；编辑时可选参数填 `-` 清空，回车保留当前值。

### 定时任务

```sh
./Ayu-go --dir /自己选择的目录 task add -id dailyjob -when daily@08:30 -cmd '自己的命令' -dir /自己的目录 -timeout 1800
./Ayu-go --dir /自己选择的目录 task list
./Ayu-go --dir /自己选择的目录 task on dailyjob
./Ayu-go --dir /自己选择的目录 task off dailyjob
./Ayu-go --dir /自己选择的目录 task run dailyjob
./Ayu-go --dir /自己选择的目录 task del dailyjob
./Ayu-go --dir /自己选择的目录 task interval 60
```

触发写法：`daily@08:30`、`week@1,3,5@09:00`、`month@1@09:00`、`every@6h`、`boot@3m`。任务命令经系统 Shell 执行；工作目录留空时使用当前用户主目录或系统临时目录。

定时任务启用显示绿色实心灯 `●`，停用显示灰色空心灯 `○`；启用状态和上次执行结果独立，启用的任务上次失败时仍显示绿灯，失败信息单独红色显示。

任务 `cmd` 可继续只填 `.py`、`.sh`、`.js` 文件路径；执行时解析首行与参数，从 PATH、PREFIX 及脚本/工作目录对应的安装结构发现解释器。路径带空格须按 shell 规则加引号；余下参数和管道保留原义。解释器缺失时记录明确错误。

任务解释器发现与任务 HOME 分开处理。继承 HOME 是存在的非根绝对目录时保留原值；HOME 为空、相对路径、不存在或 `/` 时，使用任务明确填写的工作目录，缺少工作目录时再根据脚本/解释器安装位置推导。只为该任务构造环境，不改写管理器与普通服务的 HOME。命令前显式环境赋值仍由 Shell 执行并覆盖。

### 数据、权限和升级

程序没有内置数据存放目录。没有记录且没有现有实例时，直接打开先询问目录；有记录或现有实例则直接连接，子命令也自动复用。仍可显式指定：

```sh
./Ayu-go --dir /自己的可写目录
./Ayu-go --dir /自己的可写目录 quit
./Ayu-go --dir /自己的可写目录 daemon
```

root 启动同样不依赖 HOME，不会产生 `/.config`：

```sh
su -c '/二进制完整路径/Ayu-go --dir /自己选择的目录'
```

`AYU_ROOT` 仅保留为使用者主动传入的兼容参数，不再自动生成默认值。首次指定空目录时，在所选目录下分类创建 `配置/`、`日志/` 与 `运行状态/`。目录仍须对当前运行用户可写。

`quit` 关闭管理进程，受管服务保持运行；再次选择同一实例目录后根据保存的进程信息恢复管理。

已有的 `ayu.json` 中的登记会保留，升级不会删除服务。需要导入自己已有的旧配置时显式执行：

```sh
AYU_ROOT=/自己的旧数据目录 ./Ayu-go import-legacy
```

手动迁移只导入旧文件实际登记的内容，不会预置服务。迁移后仍可在通用服务列表管理，普通新服务始终使用同一添加流程。

## 常用命令

```sh
Ayu-go                              首次询问配置与日志目录，无预设目录
Ayu-go --dir /自己选择的目录         指定共同目录后打开终端界面
Ayu-go --dir /自己选择的目录 <命令>  对该目录对应的管理实例执行命令
Ayu-go daemon | up | quit           运行 / 拉起 / 关闭守护进程
Ayu-go ipc <单行 JSON>             以当前身份向守护进程转发一次 IPC（供 App 的 root 桥用，不拉起守护进程）
Ayu-go status                       查看所有服务状态
Ayu-go start|stop|restart <标识>    管理指定服务（必须填写标识）
Ayu-go startall | stopall           按添加顺序启动 / 反序停止
Ayu-go auto <标识> on|off          设置服务自启
Ayu-go svc add -id X -exe /绝对路径 [-name N] [-args "..."] [-dir D]
               [-port P] [-url U] [-auto] [-restart=false] [-log=false]
               [-start-cmd "..."] [-stop-cmd "..."]
Ayu-go svc del|hide|show <标识>     删除登记 / 隐藏 / 恢复
Ayu-go svc tune <标识> [-restart=false] [-max N] [-backoff-max S] [-stable S]
               [-stop-timeout S] [-stop-signal TERM|INT|HUP|QUIT]
               [-start-delay S] [-env KEY=VALUE ...]
Ayu-go task list
Ayu-go task add -id X -when daily@08:30 -cmd "..." [-name N] [-dir D] [-timeout 1800]
Ayu-go task on|off|del|run <标识>
Ayu-go task interval [秒]           查看 / 设置后台检查间隔
Ayu-go storage                      查看配置和日志文件路径
Ayu-go storage set <目录|->          将配置和日志一起存放到指定目录
Ayu-go logs                         查看日志路径（兼容命令）
Ayu-go config-reload                重新读取使用者配置
Ayu-go import-legacy                手动导入自己已有的旧配置
Ayu-go install                      安装到 PREFIX/bin 或 ~/.local/bin
Ayu-go version
```

## 构建与校验

Go 1.21 或更新版本：

```sh
go test ./...
go vet ./...
make build
```

编 Android ARM64：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o Ayu-go-arm64 ./cmd/ayu
```

编 Linux ARM64：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o Ayu-go-linux-arm64 ./cmd/ayu
```

Android 原生构建依赖设备上的 `/system/bin/linker64`，Linux 构建用于 Linux 环境；两者不应混为同一二进制。
