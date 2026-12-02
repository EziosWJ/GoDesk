# GoDesk 应用升级设计

已实现。运行 `./godesk update`，使用安装所在 Linux 主机上的独立 Shell。执行账号需要能写入实际安装目录。升级运行中的实例时，请在与实例相同的 PID 和网络命名空间内操作，使用服务账号或 root。通过软链接调用时，更新目标和备份都位于链接指向的实际安装路径。

## 已确认的行为

- 操作者在 Linux 主机上显式运行 `godesk update`。命令非交互，默认查询 GitHub Latest 正式发布，`--source=gitee` 可切换到 GoDesk 的 Gitee 镜像。默认只安装更高版本，`--force` 也允许安装同版本。下载与当前安装架构对应的发布压缩包，并使用同一发布中的 `SHA256SUMS` 校验。命令输出下载源、当前构建、目标版本、经校验的目标构建和最终结果。
- 升级以命令所用的安装路径为目标。没有匹配的运行实例时，只替换二进制。恰有一个匹配实例时，平滑关闭后在原进程中执行新二进制，保留 PID、工作目录、启动参数和环境变量。该流程也适用于直接在前台启动的 GoDesk。发现多个匹配实例时退出，安装文件不发生变化。
- 新进程使用原来的数据目录。运行实例升级成功须确认新进程的构建标识符合目标且主 SQLite 健康。已启用插件仍按现有方式异步恢复，命令无需等待插件进入运行状态。
- 保留旧二进制供操作者手动恢复。旧版本能否继续使用原数据取决于新版本启动后留下的数据格式。尚无 `update` 命令的安装需要先手工替换二进制。

## 发布包与版本

现有发布流程为 `386`、`amd64`、`arm64`、`armv7`、`riscv64` 和 `loong64` 构建内嵌前端的 Linux 二进制。归档名为 `godesk_<tag>_linux_<arch>.tar.gz`，其中只有 `godesk`，校验清单记录各架构归档的 SHA-256。构建时写入原始标签、提交和 UTC 构建时间，`godesk --version` 在服务启动前输出这些信息。 [发布工作流](../.github/workflows/release.yml) · [部署说明](../README.zh-CN.md#快速开始) · [命令入口](../backend/cmd/godesk/main.go) · [构建信息](../backend/internal/buildinfo/buildinfo.go)

命令使用所选下载源的 `releases/latest` 接口取得正式发布，从返回的资产列表查找对应架构的归档和 `SHA256SUMS`。两项附件都需在所选源上可用。`v0.1` 和 `v0.1.0` 在版本比较中等价，原始标签照常用于资产查找和构建标识核对。目标版本较低，或目标版本相同且未指定 `--force` 时，命令报告无需更新并成功退出。使用 `godesk update --source=gitee --force` 可重装镜像当前的同版本构建。开发构建的 `dev` 以及其他无法比较的版本会报告原因并保留当前安装。 [GitHub Latest 接口](https://docs.github.com/en/rest/releases/releases#get-the-latest-release) · [Gitee Latest 接口](https://gitee.com/api/v5/repos/ezios/GoDesk/releases/latest) · [Go 版本比较](https://pkg.go.dev/golang.org/x/mod/semver)

## 升级流程

1. 解析实际安装路径，记录当前可执行文件身份。归档先写入安装目录内的私有暂存目录，核对完整 SHA-256 后取出唯一的 `godesk` 普通文件。运行候选的 `--version`，确认原始发布标签完全一致，并记录提交和构建时间。准备阶段允许服务继续运行。 [GoDesk 版本入口](../backend/cmd/godesk/main.go)
2. 对安装目录取得跨进程文件锁，在锁内重新确认当前可执行文件身份后统计该安装路径的实例数。服务启动时在同一把锁下用 Linux 抽象 Unix 流套接字登记。选中一个实例时，升级命令先用候选二进制的 `--version --update-protocol` 确认它支持相同的原地重启协议，再核对对端 PID 和可执行文件路径并等待对端确认重启请求。协议不兼容、正在提交的其他升级、多个匹配实例或未确认的重启请求都会使安装保持原样。 [控制端点实现](../backend/internal/update/instance.go) · [Linux Unix 套接字](https://man7.org/linux/man-pages/man7/unix.7.html)
3. 保留旧二进制为 `<安装路径>.previous`，保留安装文件的所有者、组和读写执行权限，再用同文件系统内的原子重命名替换当前二进制。没有运行实例时，命令报告替换成功和旧文件路径。 [Linux rename](https://man7.org/linux/man-pages/man2/rename.2.html)
4. 升级命令通知选中实例替换已完成。实例停止终端、监控、插件和 HTTP，关闭主 SQLite，再用原参数和环境在原工作目录执行新版。原 PID、实例控制端点和这次升级的连接跨重启保留。Shell、PTY 和内存回看内容会随终端会话结束。 [GoDesk 退出流程](../backend/cmd/godesk/main.go) · [终端生命周期](adr/0004-keep-terminal-sessions-in-process.md) · [Linux execve](https://man7.org/linux/man-pages/man2/execve.2.html)
5. 重启后的实例用实际监听地址请求 `/healthz`，主 SQLite 健康后通过原连接报告 PID 和完整构建标识。命令确认这两项与选中实例及候选文件一致后报告成功。接收替换通知后的重启等待上限为 45 秒。连接中断、执行或启动错误、构建标识不符或等待超时均报告失败，并指明新版已替换和旧文件保存位置。 [健康接口](../backend/internal/httpserver/routes.go)

## 数据与手动恢复

GoDesk 启动时先以读写方式打开 `<data-dir>/godesk.db`，执行操作者凭据、终端设置和网页快捷方式的初始化 SQL，再绑定 HTTP。当前 SQL 幂等，终端默认值只在缺失时写入。扩展宿主还会打开 `<data-dir>/extensions` 下的宿主数据库，之后异步恢复插件。现有 `/healthz` 只验证主 SQLite 连通性，无法单独确认目标版本已接管。使用相同的 `-data-dir` 参数和工作目录可定位原来的数据库及扩展数据。 [GoDesk 启动顺序](../backend/cmd/godesk/main.go) · [终端初始化 SQL](../backend/internal/terminal/001_settings.sql) · [扩展存储](extensions.md#生命周期与存储) · [现有健康接口](../backend/internal/httpserver/routes.go)

手动恢复时，先停止当前实例，再用保留的旧二进制恢复原安装路径，沿用原来的启动配置。假设二进制名为 `godesk`，请在实际安装目录中执行：

```sh
mv -- ./godesk.previous ./godesk
```

新版进程可能在报告就绪前已经写入现有数据库。恢复二进制只恢复程序文件，旧程序需能读取新版本留下的数据格式才可继续使用原数据。扩展宿主与插件业务 SQLite 使用 WAL，其中可能含有已提交的变更。 [扩展存储实现](https://github.com/EziosWJ/Extension-Host/blob/87a94ff5d9c0/internal/store/store.go#L384) · [SQLite WAL](https://sqlite.org/wal.html#the_wal_file)

如果某次发布引入旧版无法读取的数据变更，该版本的发布说明应单独说明迁移和数据恢复步骤。
