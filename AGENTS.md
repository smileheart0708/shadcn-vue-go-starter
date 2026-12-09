# AGENTS.md

## 项目定位

- 全栈起始点：Go 提供配置加载、JWT 会话、角色/capability 授权、Bun + SQLite/PostgreSQL 持久化、HTTP API，并把 `web/dist` 嵌入二进制；Vue 3 SPA 提供登录、注册、初始化、Dashboard、设置、用户管理、系统日志。
- 目标是干净的地基：**允许破坏性变更，禁止为了兼容旧结构增加包装层、迁移历史或“以后再用”的抽象**。新领域功能直接改到正确形态。

## 代码结构与边界

- Go module 名是 `main`，内部 import 形如 `main/internal/...`，不是常规模块路径。
- `main.go` 管监听、信号与关停，`application.go` 装配服务。`internal/installation` 打开数据库后准备完整 handler，初始 owner 事务提交或恢复已完成的安装后才发布。安装端点始终可用。
- `internal/account` 管账号资料、管理动作和账号策略，`internal/auth` 管登录、会话和注册事务，`internal/authorization` 管角色等级与 capability，`internal/password` 管密码校验和哈希预算。领域包声明需要的持久化接口，`internal/database/store` 提供共享 Bun 实现。
- 路由集中在 `internal/httpapi/routes_api.go`。安装完成后由 `Dispatcher` 发布业务路由，受保护路由挂入 `RequireAuth` 分组，管理路由声明动作级 capability。`account` 判断操作者能否管理具体目标，并产生响应的 `actions`。前端 capability 镜像用于 UI 和路由。
- 前端分层：`web/src/views` 页面，`web/src/components/ui` 为 shadcn 风格基础件（基于 `reka-ui`），`web/src/stores` Pinia 状态，`web/src/lib/api` ky 客户端 + zod 解析，`web/src/router` 守卫与路由元数据。

## 命令

环境：Go 1.27+、Node 24、pnpm 版本由 `web/package.json` 的 `packageManager` 固定（不要手动换版本）。

```powershell
Copy-Item .env.example .env      # 仅首次；需要 mock 时把 VITE_API_MOCKING 改成 true
cd web
pnpm install --frozen-lockfile
pnpm dev                         # 前端开发，/api 代理到 PORT（默认 8080）
```

```powershell
go run .                         # 后端，默认 http://localhost:8080
.\build.ps1                      # 全量：前端构建 + go mod tidy + go build -o app.exe（文件实际为 build.ps1）
```

验证矩阵（仓库没有 CI，本地命令就是唯一关卡）：

```powershell
go test ./...
golangci-lint run                # 配置：.golangci.toml（v2）；格式修复用 golangci-lint fmt
cd web
pnpm lint                        # ESLint + i18n 键 + Tailwind class 规则
pnpm typecheck                   # vue-tsc --build
pnpm test                        # vitest run
pnpm format:check                # Prettier 检查
```

单点验证：

```powershell
go test ./internal/httpapi -run TestErrorCodesMatchFrontendLocale
# 设置 TEST_POSTGRES_URL 为专用 PostgreSQL 测试库的连接 URL，可在真实方言上运行相同的 Store 测试。
# 测试用户须能创建 schema；每个测试独立创建并清理自己的 schema。
go test -count=1 -race ./internal/database/store
cd web
pnpm exec vitest run src/lib/polling/manager.spec.ts
```

## 生成物与跨端契约（最容易改错）

- `web/src/lib/auth/capabilities.generated.ts` 和 `web/src/lib/api/contract.generated.ts` 由 `internal/contractgen` 从 Go 目录生成，**禁止手改**；`go test ./...` 会逐字节对比。改 `internal/authorization` 的 capability、角色或 `internal/account` 的状态、管理动作后执行 `go generate ./internal/contractgen`。
- capability 字符串有两处必须同步：const 块与 `capabilityOrder` 切片（Go 不能反射 const，漏掉不会编译报错但前端永远收不到）。
- 错误码的单一事实源是 `internal/httpapi/error_codes.go`；每个 code 必须在**每个** `web/src/locales/*.json` 的 `apiError` 块有翻译。`internal/httpapi/error_codes_test.go` 双向校验，缺失或多余都失败。
- 语言包：`zh-CN.json` 是参考包；新增文案必须同时改 `zh-CN.json` 与 `en-US.json`，并保持**相同的 key 顺序**（`locales.spec.ts` 会比对 keyPaths）。禁止动态拼键；链接文案用 `@:key` 语法。
- API JSON 契约：成功 `{ success: true, data }`，失败 `{ success: false, error: { code, message } }`；前端用 `successEnvelopeSchema` 解析。请求体由 `encoding/json/v2` 以 `RejectUnknownMembers(true)` 解码，新增字段必须同时改 Go 结构体与前端 payload。
- 新增/删除 role 时保持声明顺序（生成 enum 与 rank 语义都依赖顺序）；高角色 `rank` 越大，`roleOrder` 首项即最高。

## 数据库与迁移（本项目特例）

- 本仓库的迁移是**基线**，不是已发布历史：需要改 schema 时直接改 `internal/database/dialect/sqlite/migrations/0001_baseline.sql` 和 `internal/database/dialect/postgresql/migrations/0001_baseline.sql`，**不要新增 `0002_...`**。代码/README 里的“published migrations immutable”是通用规则，此处被项目定位明确覆盖。
- 两个方言的基线必须结构等价：SQLite 时间戳为 Unix 秒、布尔 0/1；PostgreSQL 时间戳为 Unix 秒 BIGINT、布尔 BOOLEAN。`internal/database/setup_schema_test.go` 会比对两方言的 `CREATE TABLE` 集合并要求同步 `dialect.setupTables`。
- 改了基线后，本地已有数据库会因 ledger 中旧 SHA-256 不匹配而拒绝启动：SQLite 删除 `.data/data.db`，PostgreSQL 重建专用库。不要写迁移修补脚本。
- 新增/删除表时同步 `internal/database/dialect/setup_schema.go` 的 `setupTables`，否则 `TestMigrationTablesMatchSetupSchema` 失败。
- 运行数据在 `.data/`；PostgreSQL DSN 只存 `.data/database.json`，不通过 API 返回、不写日志。JWT 签名密钥存于库内 `auth_secrets`：库值优先，其次 `JWT_SECRET`（≥32 字符），否则随机生成；不要改为文件持久化。

## 配置与运行期

- 只有一份根 `.env`。Go 用 `internal/config/config.go`（`goe`）读取；Vite 通过 `vite.config.ts` 的 `envDir` 读同一目录，因此新增后端变量要改 `config.go`，新增前端变量直接 `import.meta.env.VITE_*`，不要在 Vite 里再手写 `define` 造成第二事实源。
- `PORT` 同时驱动后端监听和前端 dev 代理，改一处即可。客户端只能拿到 `VITE_*`。
- `web/dist` 被 `//go:embed` 引用；缺少它时 `go build .` 会失败，先 `pnpm build`（`build.ps1` 已按此顺序）。
- MSW mock 只在 `import.meta.env.DEV` 且 `VITE_API_MOCKING=true` 时启用；生产构建不会带入，不要把 mock 当生产数据源。

## 前端约定

- Prettier 配置 `web/.prettierrc.json`：无分号、单引号、尾逗号、LF、2 空格。生成文件在 `.prettierignore` 中，不要格式化它们。
- Tailwind 4 主题/令牌在 `web/src/style.css`；`better-tailwindcss` 规则会拒绝未知/冲突/废弃 class，不要临时发明 class 名。
- i18n 组件文案统一走语言包，不要在模板里写死用户可见字符串；页面标题/元信息按现有 `route-title` 模式接入。
- Mock 与真实请求共用 `web/src/mocks/handlers` 的 wire 形状；改 API 时同步更新对应 handler，否则 dev mock 会与后端漂移。

## 测试与完成标准

- Go 测试与源码同目录，`go test ./...` 同时跑跨边界漂移检测（生成物、错误码、locale 占位符、迁移表集合）。只改前端语言包/Go 目录也要跑 Go 测试。
- 前端测试跑 `src/**/*.spec.ts`（vitest + jsdom），以纯逻辑/状态机为主，不是组件或 E2E 测试套件；UI 改动需自行在浏览器核对。
- 完成前至少跑：`go test ./...`、`pnpm lint`、`pnpm typecheck`、`pnpm test`；涉及构建产物时再跑 `.\build.ps1`。

## 不要做

- 不要手改 `*.generated.ts`、不要新增迁移文件、不要为旧结构保留适配层。
- 不要提交 `.env`、`.data/`、`app.exe`、`web/dist`（均已被忽略）。
- 不要把业务/授权判断放进前端或 `httpapi` handler 的重复分支；授权判断放领域服务，handler 只做协议转换。
