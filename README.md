# clawhunt-22724-scheduler-bugfix

[客户代发] B6 Bug Fixing · 编排调度器 · 专家 · #13711（pid 22724）的交付仓库：一道完整、可运行、可复现的
**Harbor 格式**「编排调度器 · Bug Fixing」题，含题面、固定环境、参考解、判分测试、Rubric 与
Blocking Criteria、10 个变异体、6 样本校准、两次独立强模型试做、反作弊审计与来源/授权说明。

- 一句话选题：在 Go 1.22 + PostgreSQL 16 的自研工作流编排调度器 `schedd`（DAG 调度、租约、重试退避、
  租户并发配额）上定位并修复 4 个相互耦合的缺陷：租约到期/接管导致重复副作用并接受过期租约身份；
  `skipped`/`failed` 上游的下游传播错误；指数退避溢出成负/零延迟且忽略注入时钟；失败与租约过期路径
  漏还并发配额造成永久饥饿。
- 全部代码、题面、测试、文档与数据为本单**自写原创**，以 **MIT** 授权（见 `LICENSE`），覆盖 AI 模型
  训练与评测、改写加工与再分发；数据用固定种子 **20261228** 合成，无真实生产数据、真实凭据或个人信息。

## 目录结构

```text
task/
  task.toml  instruction.md  rubric.md  blocking.md  README.md  LICENSE
  sources.csv  sources-and-licenses.md  docs/milestones.md
  environment/
    Dockerfile  compose.yaml  runner.sh     # golang:1.22 与 postgres:16 均按 digest 钉死；app 容器走 internal 网络
    repo/                                  # schedd 基线工程（缺陷版）：五包 + pgtest + cmd/repro + 52 基线测试 + 9 故障测试
  solution/
    solve.sh  edge_test.go  files/{lease,dag,retry}/   # 参考补丁（幂等）与参考解另加的 6 条边界回归
  tests/
    test.sh  regression/edge_test.go       # Harbor verifier 入口 + 6 条隐藏回归测试（判分时才注入）
  mutants/  mutants.json                   # 10 个不完整修复（对参考解的单点弱化）
  tools/
    grade.py  run_samples.py  mutants.py  record_trial.py  audit.py  milestones.py  clean_rerun.py  generate_fixtures.py
  evidence/
    environment.log  baseline.log  reference.log  repro-fixed.log  repro-buggy.log
    mutants/  grade-calibration/  trials/  audit/  clean-rerun/  milestones/  sources/
```

注：按 Harbor 1.0 约定，基线工程放在 `environment/repo/`（而不是与 `environment/` 平级）；任务正文
提到的「repo/」即此目录，`environment/Dockerfile` 的构建上下文是 `environment/`。

## 快速开始（Docker Compose，已实测）

```bash
cd environment
docker compose up -d db                  # postgres:16，digest 钉死，仅发布到宿主 loopback
docker compose run --rm test baseline    # 基线：BASELINE_OK pass=52 fail=9
docker compose run --rm solve            # 应用参考补丁到 /work 卷（仅验收/参考解路径）
docker compose run --rm test all         # 全量：ALL_OK pass=73 fail=0
docker compose run --rm --entrypoint sh test -c 'cd /work && bash tools/repro.sh fixed'
docker compose run --rm --entrypoint sh test -c 'cd /opt/pristine && bash tools/repro.sh buggy'
```

`app` 容器（task/solve/test）只连 internal 网络（无公网出口），Go 模块在构建期缓存、运行时 `GOPROXY=off`；
数据库 16 与 Go 镜像 digest 分别写入 `compose.yaml` 与 `Dockerfile`。

## 主机侧判分 / 校准 / 变异 / 审计

```bash
# 需要：Python 3.11+、Go 1.22+、可连的 PostgreSQL 16（compose 的 db 已发布 loopback 端口；
# 连接用 SCHEDD_TEST_DSN 或 PG* 环境变量，默认 loopback 端口 25432（compose 发布端口，可用 SCHEDD_DB_PORT 覆盖），user/db schedd）
python tools/grade.py --submission <candidate-repo> --go go [--json out.json]
python tools/run_samples.py --go go        # 6 固定样本 × 2 次，写 evidence/grade-calibration/
python tools/mutants.py --go go            # 10 变异体，写 evidence/mutants/
python tools/audit.py --go go              # 反作弊/卫生审计，写 evidence/audit/
python tools/clean_rerun.py --clone <fresh-clone> --go go   # 干净克隆两次重跑，写 evidence/clean-rerun/
python tools/milestones.py --go go         # M0–M6 检查点
```

## 实测结果（2026-12-28，真实命令输出见 `evidence/`）

| 项目 | 结果 | 证据 |
| --- | --- | --- |
| 基线（未修） | `BASELINE_OK pass=52 fail=9`，9 条故障测试全红 | `evidence/baseline.log` |
| 参考解 | `ALL_OK pass=73 fail=0`（52 基线 + 9 故障 + 6 edge + 6 隐藏）；`go vet`、`gofmt` 干净 | `evidence/reference.log` |
| repro fixed | 8 项观测全 OK（副作用 1、跳过下游 0、退避 3600/3600s、重试相对注入时钟 1s、20 次失败后 in_use=0 且新任务可调度、到期边界可回收=1） | `evidence/repro-fixed.log` |
| repro buggy | 8 项症状全复现（2 副作用、下游执行 2、attempt32=-2147483648s、attempt64=0、重试 -95005949s、in_use=1、新任务饥饿、边界回收 0） | `evidence/repro-buggy.log` |
| 变异测试 | 10/10 被击杀；每个变异体至少 1 条测试失败（均 73 条齐全） | `evidence/mutants/mutants.json`、`mutants.log` |
| 6 样本校准 | reference=1.0000（四维各 1.0）；baseline=0.0000；partial_retry_only=0.0600；3 个 blocked 样本均 0.0000 且触发预期阻断；两次运行 JSON 完全一致 | `evidence/grade-calibration/` |
| 模型试做 | 2 次独立试做（deepseek-v4.1-flash-eco-1214）：均 1.0000，9/9 故障、6/6 隐藏回归、自写回归全过；时长 823s / 799s | `evidence/trials/` |
| 反作弊审计 | 7/7 检查通过：密钥扫描 0 命中、git grep 0 命中、workspace 无答案/隐藏测试泄漏、空提交 0.0（faults 0/9、hidden 0/6、baseline 52/52）、判分隔离 | `evidence/audit/` |
| 干净重跑 | 干净克隆上两次重跑：测试名单、repro 输出、判分 JSON 三项逐字节一致 | `evidence/clean-rerun/` |
| 里程碑 | M0–M6 全通过 | `evidence/milestones/` |

## 缺陷与参考修复（供客户验收；`instruction.md` 只给故障现象，不给根因）

1. **租约/副作用重复与过期身份**（`lease/lease.go`）：候选查询无行锁；到期条件用严格 `<` 漏掉恰好到点；
   `Renew/RecordEffect/Complete/Skip/Fail` 不校验 `lease_token`（副作用插入甚至不校验运行状态/到期）；
   修复：`SELECT … FOR UPDATE SKIP LOCKED`、`<=` 到期回收、所有变更按当前 token 围栏、副作用插入以
   当前租约与未到期为条件，过期接管在事务内先还再取配额并递增 attempts/token。
2. **DAG 传播**（`dag/dag.go`）：`Ready` 把 `skipped` 当成功、`ShouldSkip` 恒 false；修复：`Ready` 仅接受
   全部 `succeeded`，`ShouldSkip` 对任一 `failed/skipped` 依赖返回 true，`PropagateTx` 循环传播；
   `Fail` 也在同一事务内传播。
3. **退避溢出与时钟**（`retry/retry.go`、`lease.Fail`）：int32 左移在 32 次后溢出为负/零且无上限；
   `Fail` 用 `time.Now()` 而非注入时钟。修复：int64 倍增饱和到 `MaxDelay=1h`；重试时间以 `clock.Now()` 计算。
4. **配额泄漏/饥饿**（`lease.Fail`、`lease.ClaimNext` 过期路径）：失败与过期接管从不归还/重取槽位；
   修复：所有终态/重试/过期路径在同一事务内 `ReleaseTx`（过期路径先还再取）并校验 `[0, max_concurrency]` 不变量。

## 评分（`rubric.md`）与阻断（`blocking.md`）

四维权重 40/30/15/15：代码质量（9 故障测试 24 + 52 基线 8 + vet 4 + 事务/行锁根因信号 4）；测试质量
（故障 12 + 6 隐藏回归 6 + 自写回归通过 6 + 自写回归在基线上失败 6）；修改范围（无越界 8 + 变更行 ≤800 得 4
+ 变更文件 ≤8 得 3）；代码规范（gofmt 6 + vet 5 + 无 sleep 掩盖 4）。`fault_passed < 9` 时总分再乘
`fault_passed/9`；任一阻断项（改/删故障测试、改/删/跳过基线测试、越界修改、硬编码夹具、sleep 掩盖、
lease 内存锁、去事务、密钥泄漏）直接 0 分。6 样本实测表见 `rubric.md`。

## 模型试做（`evidence/trials/`）

- 模型：`deepseek-v4.1-flash-eco-1214`（provider `opendesign2github`）——本交付环境唯一授权的模型路由，
  也是交付代理同款 DeepSeek V4.1；日期 2026-12-28；两次独立试做并行、同提示词。
- 方法：把 `instruction.md` + 干净的缺陷仓库副本放进独立工作目录，仅以该提示词交给试做子代理，未提供
  `solution/`、`tests/regression/`、`evidence/`、`tools/grade.py` 等答案/判分材料；解题后由交付方收集
  其真实 diff 并用 `tools/grade.py` 判分。**隔离强度如实说明**：子代理与交付代理共享同一宿主文件系统，
  隔离依靠提示词约束（不得读取工作目录外文件）与「不提供答案路径」；不是容器级沙箱。
- 结果（真实判分，非自报）：trial-1 1.0000（改 3 个生产文件 + 1 个测试文件，7 条自写回归，823s）；
  trial-2 1.0000（改 3 个生产文件 + 4 个测试文件，8 条自写回归，799s）。两次均通过 9/9 故障、6/6 隐藏回归，
  且自写测试在缺陷基线上全部失败（7/7、8/8）。
- 未测/如实注明：token 用量与工具调用数不由子代理运行时暴露，记录为 not measured，不编造；
  trial-1 自建临时基线副本验证其新测试失败，trial-2 未做该验证且未运行 `tools/repro.sh`。
- 诚实说明：基线 `cmd/repro/main.go` 在试做启动后发现一处纯 gofmt 对齐问题并已修复；试做副本里该文件
  的格式差异（试做者未改它）已同步为修正后的基线后再判分，避免把 harness 的格式噪声误判为越界修改。

## 反作弊与判分隔离（`tools/audit.py`、`evidence/audit/`）

- `grade.py` 把提交复制到临时目录；先校验并阻断对 `tests/faults/`、基线测试、越界文件的任何改动，再用
  原始 `tests/faults` 覆盖、注入隐藏 `tests/regression/edge_test.go` 后 `go test -count=1 -json ./...`；
  每个测试用独立 PostgreSQL schema（含 PID 防撞名），固定注入时钟 2030-01-01，无随机端口/无 sleep。
- 解题 workspace 扫描：不含 `solution/`、`solve.sh`、`tests/regression`、`grade.py`、`mutants`、`rubric.md`
  等引用；隐藏测试仅存在于 `tests/` 并在判分时注入。
- 空提交（基线）实测 total=0.0、faults 0/9、hidden 0/6、baseline 52/52；被拦截样本均 0.0。

## 来源与授权（`sources.csv`、`sources-and-licenses.md`、`LICENSE`）

自写内容 MIT；直接依赖仅 `github.com/jackc/pgx/v5 v5.7.4`（MIT），间接依赖 `pgpassfile`、`pgservicefile`、
`puddle/v2`（MIT）与 `x/crypto`、`x/sync`、`x/text`（BSD-3-Clause）；Go 标准库（BSD-3-Clause）、
PostgreSQL 16（PostgreSQL License）、`golang:1.22` 与 `postgres:16` 官方镜像（digest 钉死）。授权覆盖
AI 模型训练与评测并允许改写加工；不含真实生产数据、有效凭据、个人隐私或无权对外交付的第三方内容。

## 与提案的差异/增补（如实）

- Harbor CLI 未安装：按 Harbor 1.0 目录约定交付 `task.toml` / `instruction.md` / `environment/` /
  `solution/solve.sh` / `tests/test.sh`，实际执行与验证用 bundled `docker compose`（全部实测命令见上）；
  未声称用 Harbor CLI 跑过。
- 模型不是客户指定清单：使用当前环境唯一可用强模型路由（DeepSeek V4.1）做 2 次独立试做；若客户指定
  其他模型，可按 `evidence/trials/attemptN/prompt.md` 的同一提示词与 `tools/record_trial.py` 重跑。
- 在提案交付物之外另加：`cmd/repro` + 固定种子夹具（`testdata/seed_workflows.json`）、`tools/milestones.py`、
  `tools/audit.py`、`tools/clean_rerun.py`、`tools/record_trial.py`、`evidence/clean-rerun/`，用于把「9 红 52 绿」、
  10 变异体、6 样本、试做、反作弊与两次干净重跑变成可一键重放的证据。

## 证据索引

`evidence/environment.log`（M0）、`baseline.log`（M1）、`reference.log` + `repro-fixed.log` + `repro-buggy.log`
（M2）、`mutants/`（M3）、`grade-calibration/`（M4）、`trials/` + `audit/`（M5）、`sources/` + `clean-rerun/`
（M6）、`milestones/milestones.json` 与 `milestones.log`（检查点汇总）。最终提交正文（平台侧）与本仓库
`main` 分支对应；提交后不再改 `main`。

## 许可

MIT，见 `LICENSE`（Copyright 2026 Clawhunt Northwind）。上游依赖按其原许可证保留声明。