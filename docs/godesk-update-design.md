# GoDesk 应用升级设计

状态为设计记录，待实现。

## 已确认的行为

- 操作者在 Linux 主机上显式运行 `godesk update`。命令非交互，从 GoDesk 官方 GitHub 仓库查询 Latest 正式发布，只在其版本号高于当前安装版本时升级。下载与当前安装架构对应的发布压缩包，并使用同一发布中的 `SHA256SUMS` 校验。命令输出当前版本、目标版本和最终结果。
- 升级以命令所用的安装路径为目标。没有匹配的运行实例时，只替换二进制。恰有一个匹配实例时，平滑关闭后在原进程中执行新二进制，保留 PID、工作目录、启动参数和环境变量。该流程也适用于直接在前台启动的 GoDesk。发现多个匹配实例时退出，安装文件不发生变化。
- 新进程使用原来的数据目录。运行实例升级成功须确认新进程的构建标识符合目标且主 SQLite 健康。已启用插件仍按现有方式异步恢复，命令无需等待插件进入运行状态。
- 保留旧二进制供操作者手动恢复。旧版本能否继续使用原数据取决于新版本启动后留下的数据格式。当前 `v0.1` 需要先手工替换一次，迁移到支持升级命令和重启协调的版本。

## 发布包与版本

现有发布流程为 `386`、`amd64`、`arm64`、`armv7`、`riscv64` 和 `loong64` 构建内嵌前端的 Linux 二进制。归档名为 `godesk_<tag>_linux_<arch>.tar.gz`，其中只有 `godesk`，校验清单记录各架构归档的 SHA-256。构建时写入原始标签、提交和 UTC 构建时间，`godesk --version` 在服务启动前输出这些信息。 [发布工作流](../.github/workflows/release.yml) · [部署说明](../README.zh-CN.md#快速开始) · [命令入口](../backend/cmd/godesk/main.go) · [构建信息](../backend/internal/buildinfo/buildinfo.go)

建议用 GitHub Releases API 的 `releases/latest` 取得 GitHub 指定的正式发布，从返回的资产列表查找对应架构的归档和 `SHA256SUMS`。GitHub 允许在发布时指定 Latest，因此还需比较版本号。`v0.1` 和 `v0.1.0` 在版本比较中等价，原始标签照常用于资产查找和构建标识核对。已是相同或更高版本时以成功结束，并报告无需更新。开发构建的 `dev` 以及其他无法比较的版本应报告原因，保留当前安装。 [GitHub Latest 接口](https://docs.github.com/en/rest/releases/releases#get-the-latest-release) · [GitHub 发布参数](https://docs.github.com/en/rest/releases/releases#create-a-release) · [Go 版本比较](https://pkg.go.dev/golang.org/x/mod/semver)

## 建议的升级流程

1. 解析命令所用的实际安装路径，记录文件身份和当前构建标识。下载归档与校验清单，在临时文件中核对归档的完整 SHA-256，再取出归档中的单个 `godesk` 普通文件。运行候选文件的 `--version`，确认标签与 GitHub 返回的原始标签完全一致，并记录候选的提交和构建时间，以便核对重启后的运行身份。整个准备阶段可以在服务运行时完成。发布查询、下载、校验或候选版本核对失败时，保留当前安装并报告原因。 [Go `os.Executable`](https://pkg.go.dev/os#Executable) · [GoDesk 版本入口](../backend/cmd/godesk/main.go)
2. 对安装路径取得跨进程升级锁，在锁内复核当前文件身份和版本，再确认实例数。建议由启动路径登记安装路径和该实例的本地控制端点，登记与升级提交使用同一协调机制。提交时复核登记的实例仍然匹配，并避免新实例在实例计数与替换之间启动。并发升级应等待后重新判断，或明确报告已有升级。无法确认实例数、发现多个匹配实例，或单一实例无法确认接收重启请求时，结束本次操作并保留当前安装。这个步骤以安装路径识别实例，实例可以使用不同的监听地址和数据目录。
3. 建议用 Linux Unix 流套接字与选中的实例握手。运行实例登记其启动时解析的安装路径，命令通过控制端点和对端身份核对选中的实例。路径型套接字沿用本机文件权限，需处理路径长度限制和异常退出残留的节点。抽象套接字随监听引用消失，受网络命名空间隔离，并且需要通过对端凭据约束访问。Go 的 `SO_PEERCRED` 封装可提供内核记录的 PID、UID 和 GID。 [Linux Unix 套接字](https://man7.org/linux/man-pages/man7/unix.7.html) · [Linux 网络命名空间](https://man7.org/linux/man-pages/man7/network_namespaces.7.html) · [Go UnixListener](https://pkg.go.dev/net#UnixListener.SetUnlinkOnClose) · [Go `GetsockoptUcred`](https://pkg.go.dev/golang.org/x/sys/unix#GetsockoptUcred)
4. 在安装目录内准备新文件，保留可执行权限和旧二进制。用同文件系统的原子重命名将新文件放到原安装路径。保留旧二进制或替换失败时报告错误，当前安装继续可用。没有运行实例时，到此报告已替换，并输出新版本和旧二进制路径。 [Linux `rename`](https://man7.org/linux/man-pages/man2/rename.2.html)
5. 有匹配实例时，由该实例在收到替换已完成的通知后执行关闭流程，明确释放终端、监控、插件、HTTP 和数据库资源，再用原参数及环境在原工作目录执行新文件。可以让升级命令继续持锁，由重启交接通道允许选中的实例完成登记，并等待它报告就绪，避免重启间隙被另一启动或升级占用。成功的 `execve` 不返回，原 PID 下的新程序负责回报启动结果。既有终端的 Shell、PTY 和内存回看内容会随关闭结束。 [GoDesk 退出流程](../backend/cmd/godesk/main.go) · [终端生命周期](adr/0004-keep-terminal-sessions-in-process.md) · [Linux `execve`](https://man7.org/linux/man-pages/man2/execve.2.html)
6. 在限定时间内确认重启后的实例。建议由新版进程在完成初始化、HTTP 可响应且主 SQLite 通过健康检查后，通过重启交接通道报告 PID 和构建标识。命令核对原 PID 及准备阶段记录的完整构建标识，再报告成功。切换通知或握手中断、`execve` 立即失败、新版进程提前退出或等待超时均报告失败。若二进制已替换，错误输出同时说明该状态与旧二进制保存位置，方便手动恢复。 [GoDesk 启动顺序](../backend/cmd/godesk/main.go) · [现有健康接口](../backend/internal/httpserver/routes.go) · [运行版本信息](../backend/internal/host/host.go)

本地 Linux 实验验证了同目录替换可执行文件后，运行中的程序可调用 `execve` 切换到新版，并保留 PID、工作目录、参数和环境变量。GoDesk 的实例定位、关停和就绪交接留待实现后做端到端验证。

## 数据与手动恢复

GoDesk 启动时先以读写方式打开 `<data-dir>/godesk.db`，执行操作者凭据、终端设置和网页快捷方式的初始化 SQL，再绑定 HTTP。当前 SQL 幂等，终端默认值只在缺失时写入。扩展宿主还会打开 `<data-dir>/extensions` 下的宿主数据库，之后异步恢复插件。现有 `/healthz` 只验证主 SQLite 连通性，无法单独确认目标版本已接管。使用相同的 `-data-dir` 参数和工作目录可定位原来的数据库及扩展数据。 [GoDesk 启动顺序](../backend/cmd/godesk/main.go) · [终端初始化 SQL](../backend/internal/terminal/001_settings.sql) · [扩展存储](extensions.md#生命周期与存储) · [现有健康接口](../backend/internal/httpserver/routes.go)

手动恢复时，先停止当前实例，再用保留的旧二进制恢复原安装路径，沿用原来的启动配置。新版进程可能在报告就绪前已经写入现有数据库。恢复二进制只恢复程序文件，旧程序需能读取新版本留下的数据格式才可继续使用原数据。扩展宿主与插件业务 SQLite 使用 WAL，其中可能含有已提交的变更。 [扩展存储实现](https://github.com/EziosWJ/Extension-Host/blob/87a94ff5d9c0/internal/store/store.go#L384) · [SQLite WAL](https://sqlite.org/wal.html#the_wal_file)

如果某次发布引入旧版无法读取的数据变更，该版本的发布说明应单独说明迁移和数据恢复步骤。
