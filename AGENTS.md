# AGENTS.md：仓库开发约定

本文件适用于整个仓库。开始修改前先读本文件、[CONTRIBUTING.md](CONTRIBUTING.md) 和 [DEV_GUIDE.md](DEV_GUIDE.md)：本文件记录目录、产物与 Git 提交的硬约束，具体分层、构建标签和命令矩阵以开发指南为准。直接用户指令优先；更靠近改动文件的 `AGENTS.md` 可补充本文件。

## 1. 目录职责

| 路径 | 职责与边界 |
|---|---|
| `backend/` | Go 服务（`go.mod` 在此目录）。`cmd/server/` 是主入口，`internal/` 放 handler、service、repository、路由与基础设施代码，`migrations/` 放编号 SQL 迁移。不要把脚本、截图或实验副本放到源码包里。 |
| `frontend/` | Vue 3 + TypeScript SPA，业务源码在 `src/`；前端包管理只用 `pnpm`，不要混用 `npm`/`yarn`。 |
| `deploy/` | 部署编排、配置样例、反向代理示例、适配器与部署脚本；部署脚本测试放 `deploy/tests/`，SPA 契约测试放 `deploy/spa/`。 |
| `tools/` | CI 与 Git 钩子使用的 Python 工具及其 `test_*.py` 单测。 |
| `catalog/` | 首方模型目录。合入主线即可被运行中的服务拉取，按生产配置的标准评审。 |
| `docs/` | 产品、集成、法律与发版文档。`docs/*` 默认忽略，只有 `.gitignore` 明确放行的公开安全文档才入库。 |
| `openspec/`、`skills/`、`assets/` | 变更提案、管理技能与品牌资源；按各自已有结构新增，不混入临时产物。 |
| `scripts/` | 根级发布与检查脚本；该目录默认被忽略，新增可复用脚本优先放对应模块的 `scripts/`、`deploy/` 或 `tools/`，确需入库时只放行具体公开文件。 |
| `.githooks/`、`.github/` | 敏感信息与提交信息钩子、CI 工作流和检查配置。修改后按影响范围验证，不得为省事绕过。 |

目录与模块的完整说明见 `DEV_GUIDE.md` 第六章。改动应落在现有职责边界内，不要新建与项目无关的根级源码、审计或报表目录。

## 2. 临时文件、测试文件和构建产物

### 2.1 临时文件与本地取证

以下路径只留在本机，均被 `.gitignore` 排除：

| 路径 | 用途 |
|---|---|
| `.artifacts/<任务名>/` | 截图、录屏、导出的临时报告、调试输出、测试取证等本地产物。按任务分子目录，例如 `.artifacts/gateway-fix/screenshots/`。 |
| `.scratch/` | 会话期间的草稿、探测脚本、临时数据；不是交付目录，可随时清理。 |
| `.agents/` | 本地隔离工作树（如 `.agents/worktrees/<name>/`）与代理会话状态，不属于共享源码。 |
| `docs-local/`、`docs-sensitive/`、`.learnings/`、`private-audits/` 等 | 本地笔记或私有资料；已有忽略规则必须保留。 |

本机已有的截图与业务报表已分别归档到 `.artifacts/docs-shots/`、`.artifacts/reports/`。仓库根的 `/docs-shots/`、`/reports/` 只保留为旧工具直接落盘的忽略兜底，不是新增文件的落点。

- 临时文件不得写进 `backend/`、`frontend/`、`deploy/`、`tools/`、`docs/` 或仓库根；不要为了提交而把它们改名混进源码目录。
- `.artifacts/` 等忽略目录不是保密仓库：凭据、真实用户隐私和生产密钥仍不得写入工作区。
- 不要用 `git add -f`、`git add -A` 把本地截图、报表、会话文件或调试副本加入暂存区。

### 2.2 测试文件

测试是源码的一部分，放在下面这些位置并随对应功能一起提交：

- **Go 后端**：单元测试用 `*_test.go`，与被测包同目录；共享 stub/fixture 放 `backend/internal/testutil/`。真 PG/Redis 集成测试放 `backend/internal/repository/` 等既有包并带 `//go:build integration`，端到端测试在 `backend/internal/integration/` 并带 `//go:build e2e`。迁移文本断言在 `backend/migrations/*_migration_test.go`。
- **前端**：Vitest spec 用 `*.spec.ts` / `*.spec.tsx`，放在被测模块旁的 `__tests__/`；控制台 mock 预览的 spec 放 `frontend/dev/`。期望快照和测试一起提交；临时截图、覆盖率报告不进仓库。
- **部署与工具**：部署脚本测试放 `deploy/tests/`，SPA 验证测试放 `deploy/spa/*.test.mjs`，Python 工具测试用 `tools/test_*.py`。
- `.gitignore` 会忽略任意名为 `tests` 的目录，只有 `deploy/tests/` 例外。不要新建根级 `tests/` 存放测试；按模块就近放置。

### 2.3 可再生成的缓存与构建产物

`node_modules/`、`frontend/dist/`、`frontend/.output/`、`frontend/coverage/`、`backend/bin/`、`backend/internal/web/dist/*`（仅保留约定的 `.keep` 例外）、`*.tsbuildinfo`、`*.out`、`*.log`、Python 虚拟环境与缓存、`__pycache__/`、`*.py[cod]` 等都是依赖、缓存或构建产物，不入库。前端类型自动生成文件（如 `auto-imports.d.ts`、`components.d.ts`）也不要手工提交。

前端发布产物只输出到被忽略的 `backend/internal/web/dist/`；需要入库的只有源码、配置、迁移和依赖锁文件。改了 `frontend/package.json` 的依赖，必须同步提交 `frontend/pnpm-lock.yaml`，不能提交 `node_modules/`。

## 3. 工程与安全底线

- **公开仓库红线**：绝不提交真实 API Key、Token、Cookie、私钥、数据库 DSN、生产主机/IP、内部拓扑、真实账号/用户 ID、第三方中转域名、真实订单/回执或用户隐私。示例用明显的占位词或文档保留地址；细则见 `CONTRIBUTING.md`。
- `.gitignore` 是兜底而不是写入许可。根 `AGENTS.md` 由紧随忽略规则的 `!/AGENTS.md` 显式放行，不要删除这个例外；新增公开文档时按 `DEV_GUIDE.md` 9.8 节只放行具体文件。用 `git check-ignore -v <路径>` 确认规则来源。
- **Go 分层**：保持 `handler → service ← repository`，`handler`/`service` 不直接依赖 `repository`、`gorm`、`go-redis`（以 `backend/.golangci.yml` 的 depguard 为准）。格式化用 `gofmt`，lint 规则以 CI 固定的 `golangci-lint` 版本为准。
- **热路径与异步约束**：Redis Lua 脚本提升为包级脚本复用，禁止每个请求发送原始 `EVAL`；异步计费/写入任务不得捕获请求 `context`、`gin.Context` 或请求体，零拷贝字符串交给外部前要 clone。改网关、计费、缓存、查询前先读 `DEV_GUIDE.md` 第十一章，并检查对应守卫测试。
- **迁移与接口**：改表结构时同步 SQL 迁移与单测 DDL；改依赖装配时同步 Wire 生成物；新增接口、配置、路由或网关路径时按 `DEV_GUIDE.md` 第十章逐项核对。关键分支补回归测试，不只改实现。
- **前端**：中英文文案的 i18n 键保持一致；样式、类型检查与构建须通过，新增产品行为补 Vitest 用例。涉及前端资源嵌入时带 `-tags=embed` 验证，不能用普通 `go build` 的假成功代替。

## 4. Git 开发环境

首次 clone 或新工作区必须启用仓库自带钩子：

```bash
git config core.hooksPath .githooks
```

- `pre-commit` 检查暂存区与提交身份，`commit-msg` 检查提交信息。不要使用 `--no-verify` 绕过；报错时修正问题，若怀疑真实凭据已泄露，先停止提交并按 `CONTRIBUTING.md` 轮换凭据。
- `origin` 是日常协作远端；`upstream` 是本分支跟随的社区上游主线。历史上还存在不同历史的 `official` 远端，fetch/merge 前先核对 remote、目标分支与共同祖先，禁止把无共同历史的分支强行合并。同步上游用独立 merge 提交并保留本地定制，冲突解决后运行受影响测试与公开仓库扫描。
- 并行会话可能各自使用独立分支或 `.agents/worktrees/` 下的工作树。只修改、暂存、提交当前任务的文件；不要重置、清理、切换或覆盖其它工作树中的改动，也不要执行 `git reset --hard`、`git clean -xdf` 或强推。
- 未经用户明确要求，不推送、不打标签、不改写已有提交。提交前先看 `git status` 和暂存差异，提交后核对提交内容与工作区状态。

## 5. 提交规范

### 5.1 标题与正文

采用 Conventional Commits，标题格式为：

```text
<type>(<scope>): <中文一句话>
```

- `type` 用 `feat`（新功能）、`fix`（缺陷修复）、`perf`（性能）、`security`（安全）、`refactor`（不改变行为的重构）、`test`（补测试）、`docs`（文档）、`chore`（工程/依赖/杂务）、`ci`（流水线）、`build`（构建）。`scope` 可选，用小写英文的模块名，如 `gateway`、`auth`、`billing`、`frontend`、`deploy`、`tools`、`docs`、`git`。
- 标题直接说明改了什么、影响谁，例如 `docs(git): 补充仓库目录与提交约定`、`chore(git): 忽略本地工作树与取证产物`。不要写“update”“fix bug”之类无信息量的标题。
- 正文说明动机、行为变化与必要的影响面；可附验证命令和结果。破坏性变更在 `type(scope)!` 标记并在正文说明迁移方式。一个提交只表达一个目的，不把无关格式化或顺手清理混进来。

### 5.2 原子提交

1. 按功能拆分提交：实现、配套测试、必要文档放在同一功能提交；纯文档、测试补强、Git/构建环境治理分开提交。一次改动含多个独立功能时按可独立回滚的边界拆成多个提交。
2. 只暂存本任务文件：优先 `git add <明确路径>`；他人并行改动同一文件时只暂存自己的 hunk，不用 `git add -A` / `git add .`。
3. 检查 `git diff --cached --stat` 与 `git diff --cached` 后再提交；确认没有截图、报表、缓存、日志、凭据、构建产物或其它任务的改动。
4. 提交信息同样受敏感扫描约束，不写入真实主机、账号、邮箱、内部路径或凭据。生成式工具署名仅在用户要求时添加。

## 6. 提交前验证

每次提交前至少确认：

```bash
git diff --cached --check
python tools/check_sensitive.py
python tools/check_sensitive.py --all
```

再按改动范围执行最小充分验证，并把实际运行的命令和结果写进最终回复；没跑的检查不要声称通过。

- **仅文档 / Git 规则**：上述敏感扫描、暂存差异检查、`git check-ignore -v <路径>` 核对忽略/放行结果；不要为说明文档而声称跑过全量业务测试。
- **Go 后端**：先跑受影响包的定向单测，例如在 `backend/` 执行 `go test -tags=unit ./internal/<pkg> -run '^TestName$' -count=1`；涉及仓储、迁移或 SQL 时补 `-tags=integration` 的相关测试。完整矩阵和 Windows 已知失败见 `DEV_GUIDE.md` 第八章，不能把一个标签下的通过说成全部通过。
- **前端**：`pnpm --dir frontend exec vitest run <spec 路径>`，并按改动运行 `pnpm --dir frontend run typecheck`、`pnpm --dir frontend run lint:check` 或 `pnpm --dir frontend run build`。
- **工具 / 部署**：工具改动运行 `python -B -m unittest discover -s tools -p 'test_*.py'`；部署脚本和 SPA 契约按 `DEV_GUIDE.md` 的对应测试命令运行。

目录或提交约定变化时，同步更新本文件与 `DEV_GUIDE.md` 的相关说明。保留已验证的工程约束，不要从历史版本恢复已经失效的目录、工具或命令。
