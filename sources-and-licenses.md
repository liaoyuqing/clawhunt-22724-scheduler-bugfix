# 来源与授权说明 — schedd workflow scheduler · Bug Fixing

## 1. 结论

- 本任务的全部 Go 代码（`environment/repo/` 五包 + `pgtest` + `cmd/repro` + 测试）、SQL schema、
  `instruction.md`、`rubric.md`、`blocking.md`、`solution/`、`tests/`、`tools/`、`mutants/`、
  `evidence/` 与文档均为本单**自写原创**，无第三方代码/题库/文章摘抄，无开源仓库代码复制。
- 自写内容以 **MIT License** 授权（见仓库根 `LICENSE`），授权范围明确覆盖：**AI 模型训练与评测、
  改写加工、再分发与商用**。
- 数据全部为**固定种子 20261228 合成**（`tools/generate_fixtures.py`、`cmd/repro`、测试内的
  `task-*`/`tenant-*`/`wf-*` 标识与 2030-01-01 注入时钟）；不含真实生产数据、真实客户名、有效凭据、
  个人信息或无权对外交付的第三方内容。`instruction.md` 中的日志为合成故障现场日志。
- 容器内数据库账号/口令（`schedd`）与应用侧 DSN 均为**本地合成测试配置**，只在 compose 环境与
  运行时环境变量中出现，不是任何真实系统的凭据；仓库中不含平台 API 密钥前缀串或 HTTP bearer
  认证头字面量（审计见 `evidence/audit/audit.json`、`audit/git-grep.txt`）。
- 开源依赖仅 **pgx v5** 及其间接依赖（见 `sources.csv`）；`go.sum` 中另含上游测试依赖的**校验和条目**，
  但 schedd 代码不 import 它们、也不随仓库分发其源码。

## 2. 逐项清单（机器可读：`sources.csv`）

| 名称 | 版本 | 许可证 | 用途 | 授权/处理 |
| --- | --- | --- | --- | --- |
| schedd 任务代码与测试 | 1.0.0（本仓库） | MIT | 基线工程、参考解、判分测试、工具 | 自写，MIT，覆盖 AI 训练/评测与改写 |
| 题面/评分/阻断/文档/证据 | 1.0.0（本仓库） | MIT | 任务说明、Rubric、Blocking、里程碑、实测证据 | 自写，MIT |
| 合成夹具与故障日志 | seed 20261228 | MIT | 复现命令输入、题面日志 | 自写，固定种子生成，无真实数据 |
| github.com/jackc/pgx/v5 | v5.7.4 | MIT | Go PostgreSQL 驱动（连接池 `pgxpool`） | 上游原样使用，保留许可声明 |
| github.com/jackc/pgpassfile | v1.0.0 | MIT | pgx 间接依赖 | 同上 |
| github.com/jackc/pgservicefile | v0.0.0-20240606120523-5a60cdf6a761 | MIT | pgx 间接依赖 | 同上 |
| github.com/jackc/puddle/v2 | v2.2.4 | MIT | pgxpool 连接池间接依赖 | 同上 |
| golang.org/x/crypto | v0.31.0 | BSD-3-Clause | pgx 间接依赖 | 同上 |
| golang.org/x/sync | v0.10.0 | BSD-3-Clause | pgx 间接依赖 | 同上 |
| golang.org/x/text | v0.21.0 | BSD-3-Clause | pgx 间接依赖 | 同上 |
| Go 标准库 | go1.22（镜像）/ go1.27.1（本机验证） | BSD-3-Clause | 运行时与测试工具链 | 上游许可 |
| PostgreSQL | 16 | PostgreSQL License | 任务数据库 | 上游许可，仅作为环境服务 |
| golang:1.22 镜像 | `sha256:1cf6c45b...`（完整见 sources.csv / Dockerfile） | BSD-3-Clause + Debian 基础许可 | 任务镜像基础（digest 钉死） | 上游许可，未修改 |
| postgres:16 镜像 | `sha256:8c56a5f8...`（完整见 sources.csv / compose.yaml） | PostgreSQL License + Debian 基础许可 | 数据库服务（digest 钉死） | 上游许可，未修改 |

依赖版本来自 `go.mod`/`go.sum`（`go list -m all` 实测，见 `evidence/sources/go-list-modules.txt`）。
直接依赖只有 `github.com/jackc/pgx/v5 v5.7.4`；其余为间接依赖。`go.sum` 中未 import 的模块图条目
（testify、go-spew、go-difflib、objx、kr/pretty、check.v1、yaml.v3、x/mod、x/net、x/sys、x/term、x/tools）
仅保留在模块图/校验和中，不进入二进制、不随本仓库分发。

## 3. Harbor 任务格式

任务目录遵循 Harbor 1.0 约定（`task.toml`、`instruction.md`、`environment/`、`solution/solve.sh`、
`tests/`），未复制或分发任何 Harbor 项目代码。交付环境未安装 Harbor CLI，已用 bundled `docker compose`
完整实测（见 `README.md` 与 `evidence/`）。

## 4. 合规检查

- 无真实客户名、个人信息、真实凭据、生产数据；未粘贴第三方受版权保护内容。
- 密钥/敏感串扫描：`tools/audit.py`（`evidence/audit/audit.json`）与全树 git grep（平台密钥前缀
  模式在运行时拼接，`evidence/audit/git-grep.txt`）命中 0。
- 上游许可证保留：MIT（pgx 等）、BSD-3-Clause（Go/x 包）、PostgreSQL License（PostgreSQL）。
- 对外交付授权：MIT，含 AI 训练与评测、改写加工、再分发；作者署名 `Clawhunt Northwind`。
