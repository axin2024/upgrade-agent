# Upgrade Agent · 代码库升级与迁移助手

Upgrade Agent 帮助平台团队升级多个 PHP 和 Go 仓库共同依赖的契约，也支持单仓 Composer 迁移。它读取经授权的源文件快照，定位消费方，按兼容性波次审阅和验证补丁，并记录每个仓库实际采纳的 Git 提交。

| 能力 | 可用入口 |
| --- | --- |
| 固定基线 | 命令行读取本地白名单，工作台确认文件摘要和基线修订 |
| 定位阻断 | 声明、锁文件、传递约束链、当前工具链与候选版本 |
| 检查影响 | 指向 PHP 静态调用的文件行号，同名和不确定调用进入待核 |
| 生成补丁 | Composer 锁文件、确定性替换、人工子集、可选模型子集 |
| 运行验证 | 基线与候选分别运行批准任务，记录通过、回归、既有失败和超时 |
| 审阅与交付 | 前置条件校验、采纳、退回、连带撤回和 Git 补丁导出 |
| 多仓契约迁移 | PHP、Go 与 HTTP 契约索引，动态调用待核，兼容库与消费仓联合演练，逐仓验收 |

## 启动

需要 Go 1.26、MySQL 8.4 和一个可丢弃的工作区数据库。PHP 和 Composer 由验证镜像提供。也可以先启动工作台，在验证镜像准备好之前查看盘点和补丁。

```bash
go build -o upgrade-agent ./cmd/upgrade-agent
export UPGRADE_MYSQL_DSN='upgrade:CHANGE_ME@tcp(127.0.0.1:3306)/upgrade_agent'
./upgrade-agent migrate
./upgrade-agent provision -tenant workshop -workspace pricing -actor maintainer -role maintainer
./upgrade-agent serve
```

MySQL 账户只需要该数据库的权限。给开发者和测试负责人分别签发 `reviewer`、`verifier` 凭据。把维护者的凭据填入 `http://127.0.0.1:8101/` 的连接表单，或者存放在当前终端的 `UPGRADE_WORKSPACE_TOKEN` 环境变量中。

## 跑通多仓契约升级

数据库字段升级从首页的「数据库契约」进入。维护者可以从授权 SQL 文件和元数据盘点新旧字段，在独立 MySQL 演练表验证双写、按主键回填及消费者切读，按实际差异和观测期限生成清理草稿。[字段迁移操作与 V5 验收](docs/database-contracts-v5.md)

工作台打开「多仓迁移」。从一个 PHP 提供仓、一个 PHP 消费仓和一个 Go 消费仓开始，登记授权、冻结兼容发布顺序、联合演练、导出补丁并读回真实采纳提交。发行包中的合成样例可生成各仓版本和回归脚本。 [完整操作](docs/contract-estate.md) · [2.0 需求](docs/requirements/05-多仓库契约升级.md)

## 跑通定价样例

```bash
./upgrade-agent capture -root examples/legacy-pricing -ref legacy-v1 > baseline.json
./upgrade-agent request -id pricing-baseline-1 -input baseline.json POST snapshots
./upgrade-agent request GET workspace
```

工作台可以导入 `baseline.json`。基线固定后加载 `examples/legacy-pricing/plan-options.json` 创建计划。计划将框架和两个插件的 Composer 约束作为一个前置批次，将销售报价和货币格式分开。首次把所有旧的报价调用一起替换会打坏负数信用单。用索引 `0` 生成审阅候选后，期望只改动销售报价的调用。

完整操作见 [定价升级演练](docs/pricing-walkthrough.md)。已经跑通的验证和环境见 [验收记录](docs/validation.md)，功能范围和边界见 [原始需求](docs/requirements/01-产品总览-prd.md)。

[Laravel 定价升级案例](examples/laravel-pricing/MIGRATION.md)使用实际的 Laravel 12 和 13、固定的 Composer 依赖以及一条负数信用单业务契约，可复现依赖冲突、回归拦截和人工审核后的补丁导出。

## 验证镜像

```bash
docker build -f deploy/validation.Dockerfile -t upgrade-validation:local .
export UPGRADE_DOCKER="$(command -v docker)"
export UPGRADE_VALIDATION_IMAGE="$(docker image inspect --format '{{.Id}}' upgrade-validation:local)"
./upgrade-agent serve
```

工作进程用固定镜像 ID 启动无网络、只读挂载的容器。批准的 Composer 任务禁用脚本和插件。依赖版本必须来自已审核的本地 Composer 仓库配置或镜像内的依赖准备。候选补丁保存到工作区，原始仓库只在维护者自行运行 `git apply` 时改变。

## 可选模型

管理员可以配置支持 `/v1/chat/completions` 和 JSON Schema 的服务。每个计划单独批准 token 预算，发送的数据是已命中、已授权的调用片段、函数名和该规则的审阅提示。模型返回候选索引，上线前仍需独立回归与人工采纳。 [配置与运行](docs/operations.md)

## 许可

Apache-2.0。第三方依赖见 [THIRD_PARTY.md](THIRD_PARTY.md)。
## GitHub 草稿 PR 与波次采纳

服务端通过 `UPGRADE_GITHUB_APP_ID` 和 `UPGRADE_GITHUB_APP_KEY_FILE` 启用 GitHub App，密钥文件配置为本机绝对路径。安装只需目标仓库范围，以及 Contents / Pull requests 写权限、Checks / Commit statuses 读权限。连接会检查安装令牌返回的仓库和权限。仓库负责人在「GitHub 仓库授权」填写安装编号、目标分支与必需检查。检查可写为 `check:contract:123`，末位为可选的 GitHub App 编号。状态上下文写为 `status:contract`。参见 [GitHub App 安装令牌](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app)。

审阅补丁并取得矩阵通过记录后，打开交付回执，预览要更新的路径、基线及草稿分支，确认创建草稿。重试会查找同一稳定分支上的 PR。基线变化时先导入新快照，再重新演练并批准对应交付。平台评审与合并在 GitHub 完成。工作台按当前头提交查询检查，目标分支包含合并提交并通过约定内容核验后，负责人可登记采纳。压缩合并保留实际合并 SHA。关闭 PR 或撤销授权会显示为波次阻塞。其他仓库继续通过原来的补丁回执登记。
