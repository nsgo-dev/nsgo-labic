# TASKS

## TASK-001 · Product landing page

- 状态: Done
- 风险: Medium — 新目录、纯静态单页，无 CI/认证/数据/删除操作；内容对外发布，需逐条核对文案声明
- 合入: f8c6923（无远端，Con 本地合入 main）
- 验收标准:
  1. `npm test` 全绿，测试输出真实可复现
  2. 结构断言通过：`lang`、唯一 `h1`、title/description、OG 标签、唯一 id、导航锚点、alt
  3. 页面零命中竞品名 `cirun`（不区分大小写）
  4. 无 `TODO`/`lorem`/`example.com`/本机绝对路径/占位符残留；外链均为 https 绝对地址
  5. CDP 冒烟：1440 与 390 视口无 console error、无失败请求、无横向滚动、手风琴与移动菜单可用
  6. `index.html` ≤ 120 KB；无第三方 JS；外部请求仅字体
  7. 可访问性：标题层级连续、焦点可见、正文对比度 ≥ 4.5:1、键盘可完成交互
  8. 预览截图非空白；`og.png` 为 1200×630
  9. `COPY.md` 声明台账完整，页面无客户 logo、评价、具体价格、性能百分比
  10. README 写明 `npm run serve` → `http://localhost:4173`

## 验收记录

- 第 1 轮（2026-12-12）：全量覆盖，13/13 通过；10 项验收标准逐条核对通过。
- 审查发现并修复：多余的 `aria-hidden="false"`、FAQ 内联样式、示例运行块改用 `figure`/`figcaption`。
- 风险核对：实际 diff 与 Medium 定级一致（静态页、脚本与测试，无 CI/认证/数据/发布变更）。
- 已知缺口：canonical、`og:url`、`og:image` 与 CTA 仍指向占位地址；`COPY.md` 的 `UNCONFIRMED` 声明须在产品确认后再公开部署。
- 第 2 轮：预览片段漏掉字体链接，修复于 7e22616，合入 %s；复测 13/13。
- 合入提交：%s（无远端，本地 main）
6fa01bc
6fa01bc

## TASK-002 · Purple accent

- 状态: Done
- 风险: Low — 纯视觉令牌改动，无行为变化
- 合入: db78b17（无远端，Con 本地合入 main）
- 验收记录: 第 1 轮全量通过（13/13；青色零残留；对比度 7.4:1 / 7.3:1；预览图尺寸不变）。顺带修正 OG 图标题断行导致的页脚裁切。
- 验收标准:
  1. `npm test` 13/13 通过
  2. 页面、favicon、OG 图零残留青色（`#5ce1e6`、`92, 225, 230`、`#74eaee`）
  3. 紫色对比度 ≥ 4.5:1，并写回 README
  4. 三张预览图重出，尺寸不变
  5. 硬编码的强调色透明度收为基于 `--accent` 的 `color-mix`

## TASK-003 · Rename to nsgo-labic and publish under Apache-2.0

- 状态: Done
- 风险: High — 对外开源发布，内容可被索引与克隆
- 仓库: https://github.com/nsgo-dev/nsgo-labic（PUBLIC，Apache-2.0）
- 验收记录: 第 1 轮全量通过（15/15；定价三按钮均指向 `https://t.me/nsgo_dev`；`gh repo view` 返回 PUBLIC + apache-2.0）
- 验收标准:
  1. `npm test` 全绿，含新增的定价链接与更名断言
  2. 项目内零命中 `fabic` 与 `fdaio`（预览产物除外）
  3. 三个定价按钮 `href` 均为 `https://t.me/nsgo_dev`
  4. `LICENSE` 为 Apache-2.0 全文
  5. `gh repo view nsgo-dev/nsgo-labic` 返回 PUBLIC 与 Apache-2.0
  6. 三张预览图重出、尺寸不变

## TASK-004 · Publish on GitHub Pages

- 状态: Done
- 风险: High — 公网站点，内容可被索引与克隆
- 站点: https://nsgo-dev.github.io/nsgo-labic/（main 分支根目录，HTTPS 强制）
- 自定义域名: `labic.nsgo.dev` 由协作者通过 CNAME 提交启用，实测 200；canonical 与 `og:url` 仍指向 github.io，待确认后切换
- 验收记录:
  - 声明台账 10 条由产品负责人在 2026-12-12 按现状确认，`COPY.md` 状态改为已确认。
  - 页面 200（text/html，40159 B）；`og.png` 200（image/png）；`assets/favicon.svg` 200。
  - `http://` 301 跳转 `https://`。
  - 线上内容：标题 `Labic CI runners`，3 个定价按钮指向 `https://t.me/nsgo_dev`，7 处指向仓库。
  - 线上 Chrome 实测：Space Grotesk 生效，`--accent` 为 `#a78bfa`，1440 视口无横向滚动，console 无错误。
  - Pages 首次两次 legacy 构建返回 `Page build failed.`（无错误信息），第三次构建成功；后续若再次失败，改用官方 Pages Actions 部署。

## TASK-005 · Phase 1: GitHub login and repository authorization

- 状态: Done
- 风险: High — 认证、第三方权限、用户数据
- 验收记录（2026-12-12，第 1 轮）:
  1. `go test -count=1 ./...` 全绿；26 个测试自包含，无网络与数据库依赖。
  2. 全新数据库上迁移连续执行两次通过；运行态 `GET /healthz` 200。
  3. 未登录 `/dashboard` → 302 `/login`；登出后 session 失效；伪造 state 被拒。
  4. 未选仓库 `/api/repos/{id}` → 403；安装归属经 GitHub 校验。
  5. 跨租户仓库、dashboard 与审计互不可见。
  6. session 只存 SHA-256；GitHub token AES-256-GCM 加密落库。
  7. 审计包含 login、installation_synced；登出另行记录。
  - 运行态安全检查：`no-store`、CSP、`X-Frame-Options: DENY` 均生效。
  - 已知缺口：认证端点暂无速率限制；Phase 2 起再补。

## TASK-006 · Point canonical and share URLs at the custom domain

- 状态: Done
- 风险: Low — 仅 meta 标签与文档，无行为变化
- 验收记录: 第 1 轮通过。`npm test` 16/16；线上 canonical 与 `og:url` 为 `https://labic.nsgo.dev/`，`og:image` 为 `https://labic.nsgo.dev/og.png`（200）；`nsgo-dev.github.io/nsgo-labic/` 继续可用。

## TASK-007 · Phase 2: runner creation and lifecycle

- 状态: Done
- 风险: High — 新增可兑换凭证与 GitHub 仓库管理权限
- 验收记录（第 1 轮，2026-12-12）:
  1. `go test -count=1 ./...` 45 个测试全绿；`npm test` 16/16。
  2. 创建页 token 仅出现一次；库中只有 sha256，明文查不到。
  3. 重复兑换与未知 token 401；过期 token 410；撤销后兑换与心跳均拒绝。
  4. 8 路并发兑换恰好 1 个成功。
  5. 心跳 `enrolled→running→completed` 通过，keepalive 不重复写审计，完成后越级被拒。
  6. 跨租户撤销返回 404，dashboard 不泄露他人 runner。
  7. 审计包含 runner_created / runner_enrolled / runner_started / runner_completed。
  8. agent 测试断言只兑换一次、状态顺序 running→completed、日志无任何 token。
  9. 全新数据库上 001+002 连续迁移两次通过，runner 生命周期集成测试通过。
  10. 运行态冒烟：健康检查 200，非法兑换与心跳 401；compose 配置可解析。
  - 顺带修复：`LABIC_LISTEN` 未设置时监听空地址（绑定 80 端口），已补默认值与测试。
  - 已知缺口：兑换与心跳端点暂无速率限制；registration token 通过命令行参数传给 config.sh（同机进程可见），后续可改为文件句柄传递。

## TASK-008 · Phase 3: machine authorization and org migration

- 状态: Done
- 风险: High — 新增长期机器凭证与数据导出
- 验收记录（第 1 轮，2026-12-12）:
  1. `go test -count=1 ./...` 56 个测试全绿；`npm test` 16/16。
  2. 机器 token 仅页面出现一次、库中只存 sha256；撤销后认领与心跳 401。
  3. 认领只返回本机器 pending runner；4 路并发认领先到先得、无重复执行。
  4. 机器模式 agent 连续处理两个作业，状态顺序 running→completed，日志无 token。
  5. 撤销机器连带撤销其 pending/enrolled/running runner，之后心跳 401。
  6. 配额把机器 runner 一并计算（沿用 ActiveRunnerCount）。
  7. 全新数据库 001+002+003 连续迁移两次通过；机器与导出集成测试通过。
  8. 导出扫描无 token/session/private_key；空库导入后用户/安装/仓库/机器/审计一致；重复导入行数不变。
  9. `docs/migrate-org.md` 覆盖 fdaio → nsgo-dev 的 App、导出、导入、重新安装与验收步骤。
  - 已知缺口：机器数量无上限；机器 labels 目前只作展示，不参与调度（runner label 创建时指定）。

## TASK-009 · Phase 4A: GCP project authorization and VM provisioning

- 状态: Done
- 风险: High — 云凭证与真实资源创建
- 验收记录（第 1 轮，2026-12-12）:
  1. `go test -count=1 ./...` 66 个测试全绿（fake GCP，无网络）；`npm test` 16/16。
  2. SA JSON AES-256-GCM 加密落库：密文不含 private_key/BEGIN，接口不回显；日志无密钥。
  3. 校验失败返回 502 且不落库（测试断言账户数为 0）。
  4. 实例 spec 断言：project/zone/机型/镜像/`labic-machine-token`/`labic-url` 均正确，审计含 cloud_machine_created。
  5. 撤销机器：先吊销 token 再删除实例；删除失败置 cleanup_failed 并写审计，重试成功后清除；跨租户撤销 404、创建 403。
  6. 云机器计入 `LABIC_RUNNER_MAX_ACTIVE`（沿用 ActiveRunnerCount）。
  7. 全新库 001–004 连续迁移两次通过；云账户与导出集成测试通过。
  8. `docs/gcp.md` 覆盖启用 API、服务账号角色、镜像契约、bootstrap、撤销顺序与排错。
  - 已知缺口：网络固定为 `global/networks/default`；实例开机后由镜像或启动脚本拉起 agent，未做实例健康检查；撤销云账户前需先撤销其机器（已在文档标注）。

## TASK-010 · Phase 5A: credits for platform machines

- 状态: Done
- 风险: High — 积分即用户权益，涉及扣费正确性
- 验收记录（第 1 轮，2026-12-12）:
  1. `go test -count=1 ./...` 73 个测试全绿；`npm test` 16/16。
  2. CLI 实测：`platform-machine` 建系统机器并打印 token；`credit` 加分并写流水/审计；`balance` 显示余额与最近流水。
  3. BYOC（用户机器）runner 完成：余额不变、无扣费流水（测试断言）。
  4. 平台 runner 完成：`billed_minutes` 向上取整，Linux/Windows/macOS 分别扣 1/2/6 积分每分钟，流水含单价快照。
  5. 余额低于一分钟单价：创建 402；已排队 runner 认领 402 并释放回 pending；在途作业照常结算，余额可为负。
  6. 系统机器不出现在用户 dashboard 或机器列表；用户撤销系统机器返回 404。
  7. 余额与流水按 user_id 收口；无跨用户接口。
  8. 全新库 001–005 连续迁移两次通过；计费集成测试通过。
  - 顺带修复：Phase 4A 的 GCP 目标只建机器没建 runner，现会一并排队。
  - 已知缺口：只在 completed/failed 时结算，失联 runner 不计费；导出/导入未包含余额、流水与系统机器；系统机器暂无撤销命令。

## TASK-011 · Hide cloud hosts by default

- 状态: Done
- 风险: Low — 配置开关与 UI 隐藏，无数据变化
- 验收记录: 第 1 轮通过。默认关闭：dashboard 无 Cloud accounts / Connect GCP / gcp 目标，`POST /cloud/gcp` 404；平台机器创建与计费测试照常通过。`LABIC_CLOUD_ENABLED=true` 时原有云测试全绿。`npm test` 16/16。

## TASK-012 · Agent registry, live presence and groups

- 状态: Done
- 风险: High — 新增长期 agent 令牌与认证端点、数据库迁移、第三方依赖 `coder/websocket`，并新增长连接攻击面
- 分支: feature/agent-registry
- 验收标准:
  1. `go build ./...`、`go vet ./...`、`go test -race ./...`、`npm test` 全绿，输出真实可复现
  2. 全新数据库连续迁移两次成功；既有表结构与行为无变化
  3. enroll token 二次使用返回 401、过期返回 410；无 token 或坏 token 调 metrics/stream 返回 401
  4. 注册后 dashboard 出现该 agent；标签精确等于由画像推导的期望值，含内存档位边界用例
  5. 本地实跑：agent 启动后 ≤5s 显示 online；指标按配置间隔刷新；kill agent 后 ≤5s 显示 offline
  6. 同一 agent 重启复用 state 文件，不产生重复行；被吊销后 agent 退出并报错
  7. 建组 + Assign 后表格组列变更，`GET /api/agents` 与页面一致；跨用户不可见（两个用户断言）
  8. `agent.json` 权限 0600；平台侧只存 token 哈希；日志与页面不出现明文 token
  9. 超大 body → 413；畸形 JSON → 400；越界指标值 → 400；均不写库
  10. 超频上报 → 429 且带 `Retry-After`，正常频率不受影响
  11. 无 token / 坏 token 打 WS → 401 且未升级（响应头无 `Upgrade`）
  12. 连接数达上限 → 503，同时 metrics POST 仍正常
  13. 慢消费者（连上不读）→ 该连接被关闭，其余 agent 指标上报不受影响
  14. 注入 panic 的连接 → 进程存活，`/api/agents` 与指标上报继续可用
  15. 连接反复建立/关闭后，`runtime.NumGoroutine()` 回到基线 ±10%，无泄漏
  16. `go test -race ./...` 全绿（含上述用例）
  17. 日志与页面全局搜索不出现明文 token（仅哈希入库）
- 范围外: 任务下发与执行、指标历史/时序库、agent 多组归属、agent 与 machine 自动关联、告警、多租户共享、多副本共享限流
- 回滚: 回退到 `0cbe973`；新表不被旧代码使用，必要时手工删除 `agent_enroll_tokens`、`agents`、`agent_groups`

## 验收记录

- 第 1 轮（2026-12-14）：全量覆盖，17/17 通过。
- 门禁：`go build ./...`、`go vet ./...`、`go test -race ./...` 全绿；`npm test` 16/16。
- 迁移：全新临时 PostgreSQL 上 001–006 连续执行两次通过；store 集成测试通过。
- 本地实跑：agent 启动后立即 online；指标按 1s 间隔刷新；kill 后 offline；复用 state 重启不产生重复行；撤销后 agent 退出且日志记录错误；服务端无 error 日志。
- 安全核对：WS 认证先于升级（无 token/坏 token 401 且无 `Upgrade`）；超大 body 413、畸形 JSON 400、越界指标 400、超频 429；连接上限 503 时 metrics 仍可用；慢消费者被关闭；连接反复建立/关闭后 goroutine 回落；`agent.json` 为 0600；平台只存令牌哈希。
- 风险核对：实际 diff 与 High 定级一致（认证端点、迁移、第三方依赖与长连接攻击面）。
- 合入: 05a4df2（PR #1）。

## TASK-013 · Platform sidebar layout and agent table fit

- 状态: Done
- 风险: Medium — 登录后所有页面的公共外壳与表格 DOM 改动，无认证/数据/接口变更
- 合入: PR #4
- 验收标准: 侧边栏外壳与锚点、1024/1440 无横向溢出、390 卡片化、功能与 CSRF 不变、CDP 证据。
- 验收记录（2026-12-14，第 1 轮）:
  1. `make test` 与 `npm test` 16/16 全绿；新增布局测试覆盖侧边栏链接与 section id、未登录页无侧栏、agent 页外壳、响应式样式表与 favicon。
  2. 1440/1280/1024/961/768/390/360 视口实测：页面 `scrollWidth == clientWidth`；agents 表格 `scrollWidth` 等于容器宽；侧栏 ≥961 为 sticky 列，≤960 为顶部两行导航。
  3. 390 视口 agents 行为卡片，字段标签可见；1440/1024/390 无 console 错误与失败请求。
  4. 建组/改组/撤销/建机器/建 runner 的 action 与 CSRF 未改；相关 Go 测试全绿。
  5. 风险核对：实际 diff 仅模板、CSS、favicon 与测试，符合 Medium；回滚为单提交 revert，无数据影响。

## TASK-014 · Host agent runner dispatch

- 状态: Done
- 风险: High — 新增数据库迁移，改动长期 Agent 认证流并向本机 Agent 交付 GitHub registration token，使其可执行 CI 作业
- 分支: feature/agent-dispatch
- 合入: PR #5
- 范围: 本机主机 Agent 通过认证 WebSocket 流接收并为目标 runner 执行 GitHub Actions 作业；Dashboard 可选择 Agent 目标；串行调度与未确认释放；不包含 GCP/云机器回收、Agent Group 调度、webhook 自动创建或并行作业
- 验收标准:
  1. `go build ./...`、`go vet ./...`、`go test -race ./...`、`npm test` 全绿
  2. 全新 PostgreSQL 连续执行 001–007 两次成功；既有迁移与存储测试通过
  3. 端到端测试（真实 WebSocket/HTTP，fake GitHub 与 fake Runner）：创建 agent 目标 runner → 下发 → 配置 → `running` → `completed`；执行失败时为 `failed`
  4. 同一 Agent 串行：第一作业运行中，第二个目标 runner 保持 `pending`；第一作业结束后才下发；并发调度下同一 runner 不重复分配
  5. Agent 离线时 runner 保持 `pending`；Agent 上线后自动收到下发；发送失败或未确认的分配回到 `pending`，不会卡在 `enrolled`
  6. 撤销 Agent：流被关闭，其未完成 runner 被撤销并写审计；已撤销 Agent 重连直接退出
  7. GitHub registration token 与 runner agent token 只经认证流交付给目标 Agent，日志与页面不出现明文，数据库只存哈希；跨用户指定 Agent 返回 403/404
  8. 无 `--runner-dir` 时仍可作为纯监控 Agent 使用，不接收作业；Agent 作业失败后仍可继续接收下一个作业
  9. Dashboard 渲染测试覆盖 Agent 目标选项、忙碌状态与 runner 目标列；响应式布局测试不回归
  10. 文档中的命令与实际 CLI 参数一致；提交与 PR 描述无 token、本机绝对路径、无关改动
- 边界: 分配后确认前断线释放回 pending；忙碌或离线排队等待；撤销时中止本机作业并撤销 runner；畸形/未知流消息忽略；纯监控 Agent、服务重启后重连、多租户隔离
- 回滚: 回退本任务合并提交；迁移 007 为增量新增列/索引，旧代码可忽略，必要时手工删除；不涉及云资源

## 验收记录

- 第 1 轮（2026-12-14）：全量覆盖，10/10 通过。
- 门禁：`go build ./...`、`go vet ./...`、`go test -race -count=1 ./...` 全绿；`npm test` 16/16。
- 迁移：全新临时 PostgreSQL 连续执行 001–007 两次通过，`schema_migrations` 含 001–007，`runners` 新增 `agent_id`、`dispatched_at`；`TestPostgres*` 全绿。
- 端到端：真实 WebSocket/HTTP + fake GitHub/Runner 完成创建 → 下发 → 配置 → running → completed；失败作业记为 failed；审计含 runner_dispatched/completed/failed。
- 调度：同 Agent 串行、并发认领唯一、离线排队、拒绝/断线/超时释放回 pending；跨租户目标返回 403。
- 撤销：流关闭、未完成 runner 撤销并写审计；重启的已撤销 Agent 返回 ErrAgentRevoked。
- 安全：注册 token 与 runner agent token 仅经认证流交付，库中只存哈希；页面与日志无明文 token；监控模式 Agent 拒绝作业。
- 风险核对：实际 diff 与 High 定级一致（增量迁移、认证流凭证交付、Agent 执行能力）；回滚为回退合并提交，迁移列可忽略或手工删除，不涉及云资源。
- 备注：仓库无代码 CI workflow（仅 GitHub Pages 部署），以本地全量检查为合并门禁。

## TASK-015 · GitHub job-driven agent runner pool

- 状态: Done
- 风险: High — 新增外部 webhook 认证面与数据库迁移，改变 CI 作业调度模型，Agent 长期持有并复用 runner
- 分支: feature/job-dispatch
- 合入: PR #6
- 范围: `workflow_job` webhook 接收与验签；job 落库与状态机；label 匹配与 offer/accept/reject；Agent 可复用 runner 池与负载决策；执行台账上报；Jobs/Agent 视图；移除手动 runner 创建入口；不包含 GCP/云机器、旧 machine/one-off 路径删除、Agent Group 调度、runner 自动注销、日志实时流
- 验收标准:
  1. `go build ./...`、`go vet ./...`、`go test -race ./...`、`npm test` 全绿
  2. 全新 PostgreSQL 连续执行 001–008 两次成功；既有迁移与存储测试不变
  3. Webhook 安全：正确签名 202 并落库；缺失/错误签名 401；重复 delivery 不重复建 job；超大 body 413；非 `workflow_job` 事件 202 忽略；密钥与 payload 不入日志
  4. 事件过滤：非 `self-hosted` 作业不建 job；未知仓库/安装不建 job；同一 job 的 `queued → in_progress → completed` 只更新一行
  5. Label 匹配：作业 labels 为 Agent labels 子集时才 offer；不匹配或离线的 Agent 不 offer
  6. 接受与执行：Agent accept 后领取 registration token，配置/复用 runner；`in_progress` 后 job 为 `running`，`completed` 后为 `completed`；台账含 accepted/prepared/started/finished
  7. 拒绝与负载：`--max-jobs 1` 时第二个作业被拒绝并保持 `pending`；第一个作业结束后第二个作业重新 offer 并被接受；拒绝不会立刻重复 offer 给同一 Agent
  8. 超时与断线：offer 未确认超时后 job 回到 `pending`；Agent 断线不丢 job；重连后可再次收到 offer；不会卡在 `accepted`
  9. Runner 复用：同一仓库+labels 的两个顺序作业只配置一次 runner，使用同一 runner 名；台账两条；不产生重复注册
  10. 撤销与隔离：撤销 Agent 关闭流、停止本地 runner、其未完成 job 标记失败/中止并写台账；跨租户 Agent 不能接受或上报他人 job；跨用户 Dashboard 不可见
  11. Dashboard：无「Create runner」表单；Jobs 表显示 job/仓库/labels/Agent/runner/状态/结论/台账；Agent 表显示 labels、max jobs、当前作业数；响应式布局测试不回归
  12. 文档：GitHub App 订阅 `workflow_job`、增加 `Actions: read`、配置 webhook secret；Agent 命令含 `--labels`、`--max-jobs`；台账字段与失败处理可复现
  13. 提交与 PR 描述无 token、本机绝对路径、真实业务数据或无关改动
- 边界: 仓库同步前到达的作业忽略；取消/超时由 webhook 终态覆盖；配置失败不影响后续作业；registration token 过期后重领；Agent 重启复用 state 与 runner；多租户隔离；旧 machine/one-off/GCP 路径保留但不参与新调度
- 回滚: 回退本任务合并提交；迁移 008 为纯增量新表，旧代码可忽略，必要时手工删除 `jobs`、`job_ledger`、`webhook_deliveries`、`agent_runners`；GitHub App 取消 `workflow_job` 订阅并删除 webhook secret 即可停用新流程

## 验收记录

- 第 1 轮（2026-12-14）：全量覆盖，13/13 通过。
- 门禁：`go build ./...`、`go vet ./...`、`go test -race -count=1 ./...` 全绿；`npm test` 16/16。
- 迁移：全新临时 PostgreSQL 连续执行 001–008 两次通过（8 条迁移记录）；`jobs`、`job_ledger`、`webhook_deliveries`、`agent_runners` 均存在；`TestPostgres*` 全绿。
- Webhook：错误/缺失签名 401；超大 body 413；重复 delivery 不重复建 job；非 `workflow_job`、非 `self-hosted`、未知仓库均忽略；同一 job 的 queued/in_progress/completed 只更新一行。
- 调度：label 子集匹配；不匹配或离线 Agent 不 offer；第二个 job 在 `--max-jobs 1` 时保持 pending，前一个完成后重新 offer；拒绝、超时、断线、接受后未 prepare 均回到 pending；同一 job 并发认领唯一。
- Agent/runner：真实 WebSocket/HTTP + fake runner 完成 accept → prepare → 配置 → running → completed；同一仓库+labels 的两个顺序 job 只配置一次，runner 名一致；重启复用 `runner_slots.json`；监控模式 Agent 拒绝作业；Agent 本地也校验 labels。
- 台账：平台记录 accepted，Agent 上报 prepared/started/finished；`finished` 结果只入台账，GitHub webhook 为终态权威；撤销 Agent 时未完成 job 标记 failed，写 `agent revoked` 台账并审计。
- 撤销/隔离：Agent 撤销关闭流、停止本地 runner；跨租户 prepare/ledger 返回 404；Dashboard 按用户隔离。
- Dashboard：无手动 Create runner 表单；Jobs 表显示仓库/labels/Agent/runner/状态/台账；Agent 表显示 labels、`active/max`；响应式测试通过。
- 本地实跑：真实 server + host agent + fake GitHub + 签名 webhook；job 9901 在 `labic-3-1` 执行，台账 accepted/prepared/started/finished(success)，completed webhook 后状态 completed；Dashboard 与 job 页可见。
- 审查发现并修复：接受后未 prepare 的陈旧 job 回 pending；撤销 job 补充 failed 台账；撤销 Agent 的 runner 映射不再可附加；Agent 侧增加 label 校验。
- 风险核对：实际 diff 与 High 定级一致（webhook 认证面、增量迁移、远程作业执行与台账）；回滚为回退合并提交，新增表/列可忽略或手工删除，不涉及云资源。

## TASK-016 · Queue-driven agent runner pools

- 状态: Done
- 风险: High — 重写调度与 Agent 协议，改变 runner 生命周期与执行台账归并
- 分支: feature/capacity-pools
- 合入: PR #7
- 范围: 按 repo+labels 的 pending 数量计算 desired runner；`capacity.request` / `capacity.accepted|rejected`；Agent 可复用 runner 的启动/停止与注册复用；`runner_events` 与 job 台账按 `runner_name` 归并；Queue 视图；移除逐 job offer/accept/confirm；不包含精确 job→runner 绑定、GCP/云、Agent Group、runner 自动注销、日志流
- 验收标准:
  1. `go build ./...`、`go vet ./...`、`go test -race ./...`、`npm test` 全绿
  2. 全新 PostgreSQL 连续执行 001–009 两次通过；旧路径测试不变
  3. 同一 repo+labels 3 个 pending、Agent `--max-jobs 3` → desired=3、3 个 runner、3 个 job 消费、台账 3 条
  4. 队列清空 → desired=0、停止多余 runner；新 job 到来 → 复用注册重启，不重复 config
  5. Agent `--max-jobs 1`、3 个 pending → 同时 1 个 runner，顺序完成，不超过 1
  6. 两个 Agent 按容量分配；部分接受/拒绝后剩余 pending 等待；不重复请求同一容量
  7. 不同仓库相同 labels → 独立池；runner 不跨仓库
  8. Agent 离线/上线/撤销：pending 保持、上线收敛、撤销停 runner 并失败未完成 job
  9. GitHub 将 job B 派给为 A 创建的 runner 时，台账记录 B，不误记 A
  10. Dashboard 显示每个池 pending/desired/actual 与 Agent 分配；无手动 runner 表单；响应式测试通过
  11. 文档写明无法精确绑定、capacity 协议、扩缩容与台账归并
- 边界: pending 超过容量只启动允许数量；池由多 Agent 服务时部分接受重新分配；队列清空后运行中 job 继续；Agent 重启复用 state 与注册；webhook 与 agent 台账顺序不一致以 webhook 为终态
- 回滚: 回退本任务合并提交；迁移 009 为增量新表/列，旧代码可忽略；关闭 workflow_job 订阅与 webhook secret 可停用新调度；旧 runner/machine/GCP 路径不变

## 验收记录

- 第 1 轮（2026-12-14）：全量覆盖，11/11 通过。
- 门禁：`go build ./...`、`go vet ./...`、`go test -race -count=1 ./...` 全绿；`npm test` 16/16。
- 迁移：全新临时 PostgreSQL 连续执行 001–009 两次通过（9 条迁移记录）；`jobs`、`job_ledger`、`runner_events`、`agent_runners` 均存在；`TestPostgres*` 全绿。
- 容量：3 个同池 pending + Agent `--max-jobs 3` → desired=3、3 个 runner、3 个 job 消费；队列清空 → desired=0、runner 停止；`--max-jobs 1` 时 desired 不超过 1。
- 拒绝/重试：Agent 拒绝容量请求后 job 保持 pending，30s 后重试；测试用 50ms 验证接受后 allocation 收敛。
- 池隔离：池键为仓库+labels；不同仓库相同 labels 不共享 runner；Agent 本地也校验 labels。
- 台账：Agent 上报 runner started/failed、job started/finished；平台按 webhook 的 `runner_name` 找当前 job；job B 被派到为 A 创建的 runner 时，台账记录 B，A 没有事件。
- 撤销/隔离：Agent 撤销关闭流、停止 runner、未完成 job 标记 failed 并写 `agent revoked` 台账；跨租户 prepare/ledger 被拒。
- Dashboard：Queue 视图显示 pending、`actual / desired`、Agent；Jobs 视图保留；无手动 Create runner 表单；响应式与侧栏测试通过。
- 本地实跑：真实 server + host agent + fake GitHub + 签名 webhook；job 9903 由 pending 驱动创建 `labic-3-1`，台账 started/finished，completed webhook 后 completed/success，队列清空后 runner 状态 stopped；旧 job 9901/9902 仍可见。
- 审查发现：无。风险核对：实际 diff 与 High 定级一致（调度协议重写、迁移、runner 生命周期与台账归并）；回滚为回退合并提交，新增表/列可忽略或手工删除，不涉及云资源。

## TASK-014 · Neutral card design system for the platform UI

- 状态: Done
- 风险: Medium — 所有登录页面的视觉层与主题切换，无认证/数据/接口变更
- 合入: PR #8
- 验收标准: 令牌层、托盘卡片、状态 badge、亮暗模式、动效与可访问性、截图证据。
- 验收记录（2026-12-14，第 1 轮）:
  1. `make test` 与 `npm test` 16/16 全绿；新增测试覆盖令牌齐备、组件区无裸颜色、主题按钮与脚本、托盘/卡片结构、reduce-motion 与 tabular-nums。
  2. 浏览器实测（1440/1024/390，亮/暗）：页面与 agents 表格均无横向溢出；侧栏 ≥961 固定、≤960 顶部导航。
  3. 对比度（亮/暗）：卡片描述 4.74/4.85；online badge 5.41/8.37；offline badge 与中性 pill 5.60/4.66，均 ≥4.5。
  4. `prefers-reduced-motion: reduce` 下 card/button transition 计算值 0s、tick 动画 none。
  5. Tab 序：侧栏链接 → 主题切换 → Sign out → 页面主操作 → 行内下拉 → Assign → Revoke；焦点环 2px 可见。
  6. dashboard / job / agent 注册 / machine / 登录页均截图检查亮暗两模式，无 console 错误与失败请求。
  7. 功能回归：表单 action、CSRF、接口与后端未改；Go 测试全绿；演示 agent 仍 online。
  8. 无新依赖、无外部字体/资源请求；代码、文档、提交与 PR 均未出现参考来源。
  9. 风险核对：实际 diff 仅模板、CSS、两个静态脚本与测试，符合 Medium；回滚为单提交 revert。

## TASK-015 · Per-platform one-click agent installer and onboarding fix

- 状态: Done
- 风险: High — 新增公开二进制分发端点与会下载、执行并注册后台服务的安装脚本，涉及注册 token 传递
- 合入: PR #9
- 验收标准: 一键安装脚本、token 提示、平台托管物料、dashboard 命令、本机端到端上线。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test` 与 `npm test` 16/16 全绿；新增测试覆盖脚本与二进制端点、sha256、白名单与非法 target、未配置 dist 的 404、注册页两条命令、enroll 错误文案、runner 目录就绪检查与缺脚本提示。
  2. `/install.sh`、`/install.ps1` 200 且 Content-Type 正确；配置 dist 后 `/labic-agent/darwin-arm64/labic-agent` 字节一致、`sha256` 等于实际摘要；未知 target 与 `..` 路径 404；未配置 dist 返回 404 文案。
  3. 注册页同时展示 Linux/macOS 与 Windows 安装命令，含 URL、token、`--labels labic-linux-x64`、`--max-jobs 1`，并提示 omit `--token` 会询问。
  4. `sh -n` 通过；无 token 且无 tty 退出码 2 并打印用法；伪终端下提示输入且不回显；token 不出现在脚本输出与 agent 日志。
  5. 实机端到端（macOS arm64，临时 prefix、`--no-service`）：agent 二进制 sha256 与平台一致；actions runner 2.339.0 校验通过并解压出 `config.sh`/`run.sh`；state 文件 0600；日志出现 `agent connected`；`/api/agents` 显示新 agent online，labels 为 `labic-linux-x64`。
  6. 幂等：同一 state 无 token 重跑输出 `Reusing the enrolled agent`，agents 行数不变。
  7. 错误路径：已用 token 且无 state 退出 1 并提示重新生成，输出无 token；`--monitor-only` 不下载 runner 仍上线；`--runner-dir` 缺脚本退出 1 并给出明确原因。
  8. Windows：`install.ps1` 经静态审查与匹配的 PowerShell 语义核对，本机无 Windows 运行时，未实机执行；服务/任务命令不含一次性注册 token。
  9. 回归：`make agent-dist` 六个 target 全部构建成功（补齐 Windows 磁盘用量实现）；原有 agent 注册/调度/计费测试全绿。
  10. 本地演示：platform 以 `LABIC_AGENT_DIST_DIR` 重启后注册页命令可直接复制执行，脚本安装的 agent 在 dashboard 显示 online。
  11. 风险核对：实际 diff 为分发端点、安装脚本、agent 错误提示与 Windows 构建修复，无数据/鉴权变更，符合 High 定级；回滚为 revert 单提交，已安装主机按脚本输出的停止命令处理。

## TASK-016 · Phase 1: consolidate the platform UI on Agents

- 状态: Done
- 风险: Medium — 仅模板、文案与文档；旧接口保留
- 合入: PR #10
- 验收标准: dashboard 不再出现 Machines / Authorize machine 入口，术语统一，现有 Agents 流程与测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test` 与 `npm test` 16/16 全绿；新增测试断言 dashboard 无 `id="machines"`、无 Machines 导航、无 Authorize machine 与 No machines yet 文案。
  2. Agents 注册、分组、指标、调度与安装脚本测试全部保持通过。
  3. README 术语统一为 Agents / Runners / Jobs，旧路径标注为待移除且仅保留接口。
  4. 风险核对：实际 diff 仅模板、handler 查询清理、文档与测试，符合 Medium；回滚为单提交 revert。

## TASK-017 · Phase 2A: agent sources, platform agents and job billing

- 状态: Done
- 风险: High — 数据库迁移、跨租户平台 Agent 调度与按 job 计费
- 合入: PR #11
- 验收标准: 迁移 001→010 连跑两次、平台 Agent 安装上线、跨租户调度、计费幂等与信用额度门槛、租户隔离。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16 与 `go test -race`（server/store）全绿；Postgres 测试在全新库上 001–010 迁移连跑两次通过。
  2. 平台 Agent 使用 `source=platform` 的注册 token 注册成功；`PlatformAgents` 返回该 Agent，租户的 `/api/agents` 不可见；运营账号 dashboard 显示 `platform` badge。
  3. 跨租户调度：租户仓库的 pending pool 向在线平台 Agent 发出 `capacity.request`；`/runners/prepare` 仅对已分配的 pool 返回 registration token，未分配的仓库返回 403。
  4. runner 事件与 job 事件允许平台 Agent 代表租户上报；运营账号看不到租户 job；租户 job 归属不变。
  5. 计费：余额 10，61 秒 Linux 平台 job 扣 2 积分（向上取整、1 分钟保底、费率 1），余额 8，流水含 `job_id` 与 reason `job time`，审计 `credits_charged`；重复完成 webhook 不重复扣费；取消的 job 不扣费。
  6. 信用门槛：余额 0 时不向平台 Agent 分配容量；grant 后重新调度即收到容量请求；用户自有 Agent 的既有测试在余额 0 下照常通过。
  7. Postgres 原子计费：`ChargeJobUsage` 首次成功、二次 no-op，余额、job 行与 ledger 一致。
  8. CLI：`platform-agent --login --labels --max-jobs` 生成 token 并打印安装命令；`platform-agents` 与 `platform-agent-revoke` 可用。
  9. 风险核对：迁移仅增列与默认值，无删除；回滚为 revert，旧二进制可在新 schema 上运行。

## TASK-018 · Phase 2B: GCP cloud hosts enroll as agents

- 状态: Done
- 风险: High — 真实云资源创建/删除与凭证；迁移仅增列
- 合入: PR #12
- 验收标准: Provision host metadata/startup script、注册绑定 cloud_account、撤销顺序与失败重试、云账户撤销保护、默认开关隐藏。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race` 全绿；Postgres 套件在全新库上迁移 001–011 连跑两次通过（修复 testStore 未清空 webhook_deliveries 导致的复用脏数据）。
  2. Provision host：fake GCP 收到正确 project/zone/机型/镜像与 metadata（`labic-url`、`labic-enroll-token`、`labic-labels`、`labic-max-jobs`、`startup-script` 含 install.sh、`--token`、`--runner-dir /opt/actions-runner`、`--max-jobs`）。
  3. 占位 Agent：`source=cloud`、带 cloud_account_id/instance_name/labels/max_jobs；cloud enroll token 消费后 Claim 同一行，名称与硬件更新，二次 claim 返回 NotFound；Postgres 同样通过。
  4. 撤销顺序：撤销 Agent 先吊销再删实例；删除失败置 `cleanup_failed` 并审计 `cloud_cleanup_failed`，dashboard 显示 Retry cleanup，重试成功后清除标记；成功后 cloud agents 为空。
  5. 云账户保护：存在未撤销云 Agent 时撤销云账户返回 409；撤销 Agent 后撤销成功。
  6. Provision 创建失败（quota）返回 502 并撤销占位 Agent，不残留未撤销行；`LABIC_CLOUD_ENABLED=false` 时路由 404 且页面无 Provision host。
  7. install.sh 在 root 下写入 system systemd unit（`sh -n` 通过），虚拟机启动脚本可直接使用。
  8. 风险核对：迁移仅增列与索引；无删除；回滚为 revert，残留实例可撤销或手工 gcloud 删除。

## TASK-019 · Phase 3: remove the legacy machines and runners stack

- 状态: Done
- 风险: High — 删除性迁移与旧接口/CLI/agent 模式移除
- 合入: PR #13
- 验收标准: 旧路由与 CLI 清零、迁移 001→012 连跑两次、旧表删除、测试与构建通过、文档更新。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race`（server/store/agent）全绿；Postgres 套件通过，迁移 001–012 在全新库连跑两次，并在既有 001–011 库上完成 012 升级。
  2. 旧路由（`/api/v1/enroll`、`/api/v1/machines/*`、`/api/v1/runners/*`、`POST /machines*`、`POST /runners*`）返回 404/405；dashboard 无 machine / manual runner 表单；`grep` 确认非迁移代码不再引用 `machines`/`runners` 表与 `platform-machine`。
  3. Agent CLI 只保留 host 模式；one-off 与 `--machine-token` 模式、旧 HTTP 客户端与旧 runner.assign 客户端路径已删除；`make agent-dist` 六个 target 构建成功。
  4. 迁移 012 删除 `runners`、`machines` 与 `balance_ledger.runner_id`；文件与文档注明删除性操作需先备份。
  5. 导出/导入改为 agent 清单（不含 token）与 agent 分组，导入幂等且不含 token/session/private_key/password；machines 相关旧测试删除，round-trip 测试通过。
  6. 文档：README、billing、migrate-org、gcp、jobs 更新为单一主机模型，旧 dispatch 文档删除，`.env.example` 移除已废弃的两个 TTL 变量。
  7. 风险核对：实际 diff 为删除性迁移、端点/CLI/代码移除与文档，符合 High；回滚需恢复升级前备份并 revert 提交。

## TASK-020 · Server-side pagination for list views

- 状态: Done
- 风险: Medium — store 查询、dashboard/job handler、模板与 agents.js；无迁移、无认证/计费变更
- 合入: PR #14
- 验收标准: Agents/Jobs/Audit/Job ledger 四表后端分页，/api/agents 分页与元数据，pager 可用且保留其他参数，现有测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race`（server/store）与 Postgres 套件全绿。
  2. Store 分页（Memory + Postgres）：21 agents / 25 jobs / 25+ audit / 25 ledger 的页大小、顺序与 total 正确；offset 越界返回空列表且 total 不变；Postgres 覆盖 `ActiveJobsByUser`。
  3. Dashboard：`agents_page`/`jobs_page`/`audit_page` 独立生效；第 2 页行数与 pager 文本（Page X of Y · N total）正确；链接保留其它列表页码并带对应锚点（HTML 转义 `&amp;`）；`abc`/`0` 回退第 1 页，`999` 夹到末页。
  4. `/api/agents`：返回 `agents/groups` 及 `page/pages/per_page/total`；无参数与第 1 页一致；越界夹取、非法回退；`agents.js` 按 `data-page` 请求当前页。
  5. Job 详情页账本 25 条：第 1 页 20 条、第 2 页 5 条，pager 文本与禁用态正确。
  6. 运行态（headless Chrome，真实部署）：Audit 94 条显示 `Page 2 of 5 · 94 total`，当前页 20 行，Prev/Next 保留 `jobs_page=1` 与 `#audit`；1440 与 390 视口无横向溢出（390 下 pager 314px 收在卡片内）；无 console 错误。
  7. 现有 Agents/Jobs/Audit/分组/云/安装/调度/计费测试保持通过；未新增迁移或依赖。
  8. 风险核对：diff 为 store 查询、handler、模板、CSS/JS 与测试，符合 Medium；回滚为单提交 revert。

## TASK-021 · In-place pager updates without page jumps

- 状态: Done
- 风险: Medium — 前端导航与 agents.js 刷新逻辑；无数据/接口变更
- 合入: PR #15
- 验收标准: 原地换页、无整页加载、pager 视口位置稳定、URL 与前进后退正确、焦点可见、失败回退、自动刷新继续。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race` 全绿；新增静态断言覆盖 pager.js、脚本引用、`#ledger` 与 agents.js 当前页刷新。
  2. CDP（本地真实部署，Audit 多页）：点击 Next 期间 0 次整页加载；URL 变为 `?audit_page=2#audit`；20 行；pager 视口 top 848.14 → 848.14，scrollY 不变；焦点在 Audit 标题；无 console 错误。
  3. Previous、浏览器 Back/Forward 均 0 次整页加载，页码文本与 URL 正确恢复。
  4. Agents 第 2 页：点击 Previous 原地切到第 1 页（0 加载）；等待一个 20s 刷新周期后仍在第 2 页，刷新请求为 `/api/agents?page=2`。
  5. Job 账本：0 次整页加载，20 → 5 行，pager top 848.11 → 849.09（≤2px），URL `/jobs/{id}?ledger_page=2`。
  6. 失败回退：拦截 fetch 抛错后回退普通导航到第 2 页（1 次加载）；快速双击只替换一次、1 个 pager、0 次加载。
  7. 390 视口无横向溢出；原有分页、Agents/Jobs/Audit/账本、调度/计费/UI 测试全部保持通过；无新依赖与后端变更。
  8. 风险核对：diff 仅前端脚本、模板挂钩、CSS 与测试，符合 Medium；回滚为单提交 revert。

## TASK-022 · T1 Runner log streaming

- 状态: Done
- 风险: High — 新增 job_logs 表与 agent 日志上传端点，日志可能包含敏感信息
- 合入: PR #16
- 验收标准: 运行中 job 日志增量上报并实时展示；脱敏/截断/限流/幂等/保留策略；测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race`（server/store/agent）与 Postgres 套件全绿；迁移 001–013 连跑两次通过。
  2. Agent：读取 `_diag/Runner_*.log` 完整行并携带文件内字节偏移与文件名；文件轮换偏移归零；agent 与服务端双层脱敏（`gh*_`、`github_pat_`、Bearer、token/password/secret/key=）；单行截断 500 字符；批大小 64 行 / 8 KiB；失败重试同一批（同 start_offset）；重启从文件末尾续读。
  3. Server：`/api/v1/agents/runners/logs` 校验 token/runner 归属/job 归属，拒绝非法文件名、负偏移、空批、超 64 行、超批大小；同批重发幂等；每 job 保留 2000 行，7 天过期行在写入时清理。
  4. Dashboard：job 详情页新增 Runner logs 卡片，初始渲染最近 200 行并 HTML 转义（`<script>` 不执行）；`/jobs/{id}/logs?after=` 仅返回增量并按 owner 校验；`job-log.js` 每 2 秒轮询、终态且尾部排空（5s 宽限）后停止、底部跟随。
  5. 单元/集成测试覆盖 store（memory + Postgres）幂等、tail/after、trim、prune 与 LatestJobByRunnerName。
  6. 说明：本地演示为 fake GitHub，无真实 Actions runner，未能运行真实 GitHub job；以模拟 runner 日志上报的集成测试与页面渲染验证替代，真实 job 需在有 GitHub App 凭证的环境复核。
  7. 文档 `docs/jobs.md` 增补日志端点、限流截断、脱敏、保留策略并移除对应 known gap。
  8. 风险核对：迁移仅新增表；日志双层脱敏与大小/频率限制，符合 High 定级；回滚为 revert，新增表无依赖。

## TASK-023 · T2 Automatic runner unregistration

- 状态: Done
- 风险: High — 调用 GitHub API 删除注册并新增迁移列
- 合入: PR #17
- 验收标准: 撤销 agent 与 agent 请求时注销 GitHub runner；失败记录可见可重试；幂等；测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race`（server/store/agent/githubclient）与 Postgres 套件全绿；迁移 001–014 连跑两次通过。
  2. `githubclient.RemoveRunner`：列仓库 runners 找到同名 runner 后 DELETE（installation token 走 REST；已不存在视为成功；DELETE 失败返回错误），单测覆盖找到并删除、不存在、删除失败。
  3. `POST /api/v1/agents/runners/remove`：校验 agent token、runner 归属、仓库匹配与 reason；成功 204 并写 `removed`、审计 `runner_unregistered`（reason=rebalance 另写 `runner_rebalanced`）；GitHub 失败 502、记 `failed` + 错误与审计 `runner_unregister_failed`；他人 agent 403、未知 runner 404。
  4. 撤销 agent：遍历其未 removed 的 runner 注销；失败保持 failed；dashboard Agents 卡片 Runner cleanup 列表显示 runner/agent/repo/错误与 Retry cleanup；重试成功后消失并再次审计；缺 CSRF 403。
  5. Postgres：removal 字段读写、按用户待清理列表、按 agent 列表、重新注册清除 removal 状态。
  6. 文档 `docs/jobs.md` 增补注销流程、状态与重试语义并移除 known gap；说明平台用 installation token 调 REST DELETE，removal token 仅属 runner CLI。
  7. 说明：真实 GitHub 仓库注销未在本地 fake GitHub 验证（无真实 App 凭证），以 fake GitHub 与 HTTP 桩测试覆盖。
  8. 风险核对：迁移仅增列，外部删除幂等；符合 High；回滚 revert 代码，已删除注册需重新配置 runner。

## TASK-024 · T3 Slot rebalancing across repositories

- 状态: Done
- 风险: Medium — 仅改 agent 调度行为并复用 T2 注销接口，无 schema 变更
- 合入: PR #18
- 验收标准: 空闲 slot 从零需求池迁移到排队池；先注销再注册；运行中不迁移；冷却防抖；注销失败保持旧绑定并有审计；测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race`（agent/server/store/githubclient）与 Postgres 套件全绿。
  2. Agent 测试：A 池空闲后请求 B 池，slot 先调用 `/api/v1/agents/runners/remove`（旧仓库、reason=rebalance）再对新仓库 prepare+configure，ack Count=1、绑定与状态文件更新为新池。
  3. 冷却：迁移后立即请求 C 池不触发第二次迁移；冷却过期后可再次迁移。注销失败后 30 秒内不立即重试。
  4. 运行中保护：jobActive 的 slot 在池 desired 归零后等待 job 结束，期间请求其它池不迁移；job 结束后可迁移。
  5. 注销失败：返回 502 时 ack Count=0，slot 保留旧 Key/Repository/Configured。
  6. 平台侧审计 `runner_rebalanced`/`runner_unregistered`（由 T2 端点测试覆盖），`runner_events` 记录新池 started；重启通过 runner_slots.json 恢复绑定。
  7. 文档 `docs/jobs.md` 更新 slot 迁移规则、冷却与失败处理并移除 known gap。
  8. 风险核对：diff 仅 agent 调度/测试/文档，无 schema/API 破坏；回滚 revert 恢复固定绑定。

## TASK-025 · T4 webhook delivery retention

- 状态: Done
- 风险: Medium — 新增索引迁移与保留期配置，清理历史 webhook 去重记录
- 合入: PR #19
- 验收标准: 过期 delivery id 被清理、近期保留且去重语义不变；可配置；Memory/Postgres/Handler 测试通过。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race`、Postgres 套件全绿；迁移 001–015 连跑两次通过（新增 received_at 索引）。
  2. 配置 `LABIC_WEBHOOK_RETENTION` 默认 30 天，支持 duration 覆盖，拒绝 0/负/非法值。
  3. `InsertWebhookDelivery` 接收时间戳；`PruneWebhookDeliveries` 删除早于窗口的记录；Memory 与 Postgres 单测覆盖旧记录被删、近期保留、近期重复仍被拒绝、过期 id 可重新插入。
  4. Webhook handler 在新 delivery 成功后机会式执行清理；时钟推进 31 天后旧 id 被清理、新 id 保留。
  5. 文档 README/docs/jobs.md/.env.example 更新保留期配置并移除对应 gap。
  6. 风险核对：仅新增索引与清理逻辑；无业务数据删除（仅去重记录）；回滚 revert 安全。

## TASK-026 · T5 Stale job billing reconciliation

- 状态: Done
- 风险: High — 修改计费结算触发条件与后台维护任务
- 合入: PR #20
- 验收标准: 超时未终态 job 被标记并结算、重复扫描不重复扣费、用户/云 agent 不扣费；规则写入 docs/billing.md。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race`（server/store）与 Postgres 套件全绿。
  2. 配置 `LABIC_JOB_STALE_AFTER` 默认 2h，可覆盖，拒绝非法值。
  3. Store `StaleJobs`（Memory + Postgres）只返回 accepted/running 且 started_at/accepted_at 早于窗口的 job，排除近期/终态/未开始 job。
  4. 平台 Agent 上运行 90 分钟无终态 webhook 的 job：扫描后变为 failed + conclusion `stale`，Finishing 时间=检测时间，按 90 分钟 × Linux 1 扣 90 积分（余额 100→10），ledger 含 job_id；第二次扫描 reconciled=0 且余额不变；近期运行 job 不受影响。
  5. 用户自有 Agent 的失联 job 同样标记 failed stale 但不扣费、无 ledger；`job_reconciled` 审计存在；Jobs 视图显示 stale conclusion。
  6. `RunMaintenance` 每分钟触发一次扫描，cmd/server 启动后台维护循环并随 ctx 退出。
  7. 文档 docs/billing.md 写入失联 job 规则并移除旧 known gap，README/.env.example 增加配置项。
  8. 风险核对：计费仍由幂等 `ChargeJobUsage` 保护；扫描仅在超时后触发一次；回滚 revert 后 job 维持运行态、无数据破坏。

## TASK-027 · T6 Ignored job notice for unsynced repositories

- 状态: Done
- 风险: Medium — 新增 ignored_jobs 迁移与 webhook 记账，不改变 job 过滤规则
- 合入: PR #21
- 验收标准: 未同步仓库/未知安装的排队 job 记录原因与次数；安装属主 dashboard 显示明确提示；不生成 job 行；清理策略与测试通过。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race` 与 Postgres 套件全绿；迁移 001–016 连跑两次通过。
  2. Webhook：仓库未连接但有安装记录时记录 IgnoredJob（user=安装属主，reason `repository is not connected`），同 GitHub job 重复投递累计 occurrences 与 last_seen；未知安装记录为无 owner（reason `installation is not connected`）；不创建 job 行；写 `job_ignored` 审计。
  3. Dashboard：显示 Ignored jobs 卡片（仓库、job 名、labels、原因、时间、重复次数）与「先连接仓库再重跑 workflow」提示；不向用户显示无 owner 记录。
  4. 保留：记录新 ignored job 时清理 7 天前记录（store PruneIgnoredJobs 单测覆盖）。
  5. Store：Memory 与 Postgres 覆盖 upsert 计次、按用户过滤排序、清理、UserIDByInstallationGitHubID。
  6. 文档 docs/jobs.md 更新 ignored 语义并移除旧 known gap（同时移除 T4 遗留的 webhook_deliveries 手工清理 gap）。
  7. 风险核对：新增表只记录提示数据，不改既有过滤规则；回滚 revert 后 webhook 仍忽略未知仓库。

## TASK-028 · T7 GCP host health check and configurable network

- 状态: Done
- 风险: High — 云资源开通与外部 API 读取、迁移新增云网络与健康字段
- 合入: PR #22
- 验收标准: 云账户可配网络/子网并在建实例时生效；超时未注册云主机按实例状态报错、审计、dashboard 展示排查入口；注册后清除；测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race` 与 Postgres 套件全绿；迁移 001–017 连跑两次通过。
  2. 云账户网络/子网：表单可选填写并校验字符集；Postgres/Memory 存取；非法网络名 400。
  3. GCP 客户端：实例请求使用账户网络（裸名转 `global/networks/<n>`）与子网（裸名按 zone 推导 `regions/<r>/subnetworks/<s>`），未配置沿用 `global/networks/default` 且不传 subnetwork；`GetInstanceStatus` 返回状态，404 返回 `NOT_FOUND`。
  4. 健康检查：placeholder cloud agent 超过 `LABIC_CLOUD_HOST_TIMEOUT`（默认 10m）未注册 → 查实例状态；`RUNNING` 未注册提示检查启动脚本/`/opt/actions-runner`/`LABIC_AGENT_DIST_DIR`；`TERMINATED` 提示实例状态；写 `provision_error` 与 `cloud_host_unhealthy` 审计；dashboard Agents 卡片显示错误与 docs/gcp.md 链接；已标记主机不重复检查。
  5. 注册（ClaimCloudAgent）清除 `provision_error`；维护循环每分钟调用健康检查。
  6. 说明：真实 GCP 实例未在本机创建（fake GCP + HTTP 桩覆盖请求与状态读取）；文档 docs/gcp.md 更新网络配置与健康检查章节，README/.env.example 增加 `LABIC_CLOUD_HOST_TIMEOUT`。
  7. 风险核对：迁移仅增列；健康检查只读状态并写提示字段；回滚为 revert。

## TASK-029 · T8 Agent Group in scheduling

- 状态: Done
- 风险: Medium — 调度改为按 Pool 目标组过滤，迁移新增 pool_groups 表
- 合入: PR #23
- 验收标准: 可将仓库+labels 的 pool 目标指向一个 Agent Group；仅目标组内的 enrolled agent 收到该 pool 的 capacity 请求；切换目标时释放旧组并分配新组；非目标组与平台 agent 不接收；无效输入 400、无 CSRF 403、跨用户删除 404；测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race` 与 Postgres 套件全绿。
  2. Store：Memory 与 Postgres 覆盖设置、更新（同一仓库+labels 复用记录）、按用户列出、生效查询、跨用户组拒绝、删除与删除后查询。
  3. Scheduler：两组各一名 enrolled agent，pool 指向组 1 时仅组 1 收到 desired=1 容量请求；切到组 2 后组 1 收到 desired=0 释放、组 2 收到 desired=1 并分配；未设目标组时行为不变；非目标组与平台 agent 不匹配。
  4. Dashboard：Groups 卡片展示 pool 目标、支持选择仓库、labels、组提交与 Remove；非法仓库/labels/组 id 返回 400，缺 CSRF 返回 403，审计记录 `pool_group_set`、`pool_group_deleted`。
  5. 文档 docs/jobs.md 增加 Group targets 章节。
  6. 风险核对：新增表只记录目标映射；调度仅在设置目标组时收紧匹配；revert 后回到纯 labels 匹配。

## TASK-030 · Reusable runner lifecycle for real GitHub jobs

- 状态: Done
- 风险: High — agent 进程生命周期与 runner 注册复用，影响真实 job 执行
- 合入: PR #25
- 验收标准: runner 注册可跨 job 复用；停止时终止整个进程组；连续多个 job 不重复 config；停止后重启复用注册；测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race -count=1 ./internal/agent` 与 Postgres 套件全绿。
  2. `ShellRunner.Configure` 移除 `--ephemeral`，保留 `--unattended --replace`；runner 在 job 完成后保持注册，可在队列清空后停止进程并在下次容量请求时直接执行 `run.sh`，不重复 `prepare`/`config.sh`。新增脚本测试断言配置参数不含 `--ephemeral`。
  3. 进程组：Unix 使用独立进程组（Setpgid），停止时向进程组发送 SIGTERM，超时后 SIGKILL；Windows 使用进程 Kill。新增脚本测试启动子进程并在取消后断言子进程已退出。
  4. 现有容量测试覆盖 desired 2 → 0 → 2 只配置一次、不重复 prepare；日志、注销、重平衡测试保持通过。
  5. 说明：本机未使用真实 GitHub App 与真实 actions runner 执行 GitHub job（待真实凭证与公网入口验收）；以真实 shell 脚本模拟进程树与现有 fake 测试验证。
  6. 文档 docs/jobs.md 说明 runner 注册在 job 之间保留、停止进程组并在下次请求复用注册。
  7. 风险核对：仅改 runner 配置参数与停止信号，不改协议/表结构；回滚为 revert，并重启本机 agent。

## TASK-031 · Match GitHub macOS default label

- 状态: Done
- 风险: Medium — 调度标签匹配增加 macOS 别名
- 合入: PR #26
- 验收标准: macOS agent 同时匹配 `macos` 与 `darwin` 系统标签；Linux 与其他系统匹配不变；测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `make test`、`npm test` 16/16、`go test -race -count=1 ./internal/server ./internal/agent` 全绿。
  2. 服务端 `labelsMatchAgent` 将 darwin/macos 视为同一系统标签，macOS agent 可匹配 `[self-hosted, macOS, ARM64, ...]`；linux job 不会匹配 darwin agent，macos label 不会匹配 linux agent。
  3. Agent `servesLabels` 同样接受 darwin/macos 别名；新增 darwin 测试覆盖。
  4. 文档 docs/jobs.md 说明 GitHub 默认 macOS 标签匹配同一主机。
  5. 风险核对：只改标签可用集合，不改存储与协议；回滚为 revert。

## TASK-032 · Self-hosted CI workflow for nsgo-labic

- 状态: Done
- 风险: High — 新增 GitHub Actions 工作流规则（CI）
- 合入: PR #27
- 验收标准: 新增 workflow 在 self-hosted macOS 标签 runner 上运行 `make test`、`npm test` 与临时 PostgreSQL 的 `make test-db`；临时库脚本自清理；文档说明前置条件；测试全绿。
- 验收记录（2026-12-15，第 1 轮）:
  1. `.github/workflows/ci.yml`：push main、pull_request、workflow_dispatch 触发；权限 contents: read；并发组按 workflow/ref 取消旧运行；runs-on 为 `[self-hosted, macOS, ARM64, labic-macos-arm64]`；步骤补齐 Homebrew PATH 后执行 `make test`、`npm test`、`./scripts/ci-test-db.sh`。
  2. `scripts/ci-test-db.sh`：检查 initdb/pg_ctl/createdb；在 `/tmp/labic-ci-pg.XXXXXX` 初始化临时集群（unix socket、不监听 TCP、fsync 关闭），创建 `labic_test` 并以 `LABIC_TEST_DATABASE_URL` 运行 `make test-db`；EXIT/INT/TERM 清理集群与目录。本机实跑通过且无残留目录/进程。
  3. README 增加 Continuous integration 章节，说明 runner 标签、Go/Node/Chrome/PostgreSQL 前置条件与 `--labels labic-macos-arm64`。
  4. `make test`、`npm test` 16/16、`go test -race -count=1 ./internal/server ./internal/agent` 全绿。
  5. 说明：真实 GitHub workflow 触发与 actions runner 执行需真实 GitHub App 凭证和公网 HTTPS 入口，当前环境仅有 fake GitHub；已在本机验证临时 PostgreSQL 脚本与仓库检查。
  6. 风险核对：仅新增 CI 工作流与测试脚本，不修改运行时代码或数据库；回滚为 revert，工作流随之停用。

## TASK-033 · Live CI setup runbook

- 状态: Done
- 风险: Low — 仅新增运行手册与 README 链接
- 合入: PR #28
- 验收标准: 文档覆盖真实 GitHub App 创建与权限、公网 HTTPS 与凭证环境、仓库连接、本机 agent 注册、CI 验证清单与排障；无真实凭证或本机路径；测试通过。
- 验收记录（2026-12-15，第 1 轮）:
  1. 新增 `docs/live-ci.md`：控制面公网 HTTPS 与环境变量清单、GitHub App 回调/Setup/Webhook URL 与权限、密钥不入库、`make agent-dist`、本机 enrollment 与 `--runner-dir` 用法、CI 前置工具、七步接管验证清单与排障。
  2. README 的 Continuous integration 章节链接到运行手册。
  3. 文档仅含占位符（`<host>`、`<enrollment-token>` 等），无真实凭证、用户名或本机绝对路径。
  4. `make test`、`npm test` 16/16 全绿；无代码/迁移变更。
  5. 说明：真实 GitHub 端到端接管仍需按手册提供 App 凭证与公网入口后在真实仓库验证。
  6. 风险核对：纯文档变更，符合 Low；回滚为 revert。

## TASK-034 · Refresh README phase status and make `npm test` work on Node 22/24

- 状态: Done
- 风险: Low — 仅文档与测试脚本参数改动，不改运行时
- 合入: PR #29
- 验收标准:
  1. `package.json` 是合法 JSON，`scripts.test` 等于 `node --test`，不含目录参数
  2. `npm test` 在 Node 24 与 Node 26 下均通过（16 tests / 16 pass / 0 fail），需 `CHROME_PATH=/usr/bin/chromium`
  3. README 的 `Phase status` 不再出现 `Next: runner log streaming` 之类把已完成项列为下一步的描述；其中提到的每个功能都能在 TASKS.md 找到对应 Done 任务
  4. `make test` 与 `./scripts/ci-test-db.sh` 仍通过
  5. diff 只包含 `package.json`、`README.md`、`TASKS.md`
- 验收记录（2026-12-16，第 1 轮）:
  1. `package.json` 解析通过，`scripts.test` 为 `node --test`。
  2. Node 26：`make test`、`npm test`（16/16）、`./scripts/ci-test-db.sh` 全绿；Node 24：`PATH=/opt/memoh/toolkit/bin:$PATH CHROME_PATH=/usr/bin/chromium npm test` 16/16 通过。
  3. README `Phase status` 移除过期的 Next 描述，改为列出 TASK-022 至 TASK-033 已完成的日志流、注销、重平衡、保留期、失联计费、忽略通知、GCP 健康检查与网络、Agent Group 调度、runner 复用、macOS 标签、自托管 CI 与运行手册。
  4. 风险核对：仅改测试脚本参数与文档，无运行时/API/schema 变更；回滚为 revert。

## TASK-035 · Reserve one minute of credits per in-flight platform job

- 状态: Done
- 风险: Medium — 改调度门禁逻辑，不改计费结算、schema、CLI
- 合入: PR #30
- 验收标准:
  1. 在途平台 job 的预留按 agent 费率计算；`Balance − 预留 < rate` 时该平台 agent 不再分配容量
  2. 余额 3、1 个在途 linux 平台 job → 平台 linux agent 最多再分配 2 个 slot
  3. 用户自有 agent 与 `source=cloud` agent 的分配不受余额/预留限制
  4. job 终态结算后，再次调度的可用余额与预扣计算一致
  5. `make test`、`npm test` 16/16、`./scripts/ci-test-db.sh` 全绿
  6. `docs/billing.md` 与实现一致
  7. diff 不含迁移、CLI、计费结算与前端改动
- 验收记录（2026-12-16，第 1 轮）:
  1. `internal/store` 新方法 `ReservedPlatformCredits` 按 accepted/running 的平台 job 与对应 agent OS 费率计算预留（memory 与 Postgres，含 Postgres 测试）；缺 agent 不计，费率缺失回退到 1 分钟。
  2. `internal/server/jobs_scheduler.go` 用 `balance − reserved` 作为可用余额，按 agent 费率逐 slot 扣减；已分配的 platform slot 也计入占用，释放时加回，同一笔余额不会重复花。新增 scheduler 测试覆盖：余额 3 + 1 在途 → 2 slot；余额 1 + 1 在途 → 不分配；多 agent 共享余额；用户自有/cloud agent 不受限；结算后预留释放。
  3. 风险核对：只改调度门禁与文档，无 schema/CLI/结算/前端变更；回滚为 revert。运行中的 job 仍不会被停止。
  4. `make test`、`npm test` 16/16、`./scripts/ci-test-db.sh` 全绿（Bob 与 Con 各自复跑）。
  5. 说明：未做真实服务器/CLI 手工运行，由自动化测试覆盖。

## TASK-036 · Manual Stop / Start for GCP cloud hosts

- 状态: Done
- 风险: Medium — 新增 GCP API 调用、handler 与按钮；不改 schema 与自动调度
- 合入: PR #31
- 验收标准:
  1. `gcp.Client` 有 `StopInstance` / `StartInstance`，HTTP 实现调用 `instances/{name}/stop` 与 `/start`，fake HTTP 测试验证方法、路径与错误映射
  2. 两个 POST 路由要求登录、CSRF、按 user id 校验归属；非 cloud agent 返回 400；GCP 失败返回 502 且不泄露凭证；成功写审计并 303 回 `/dashboard`
  3. Dashboard 上 cloud agent 出现 Stop / Start 按钮（带 CSRF）；操作后卡片与 `GET /api/agents` 状态一致
  4. `docs/gcp.md` 有 Stop/Start 章节，说明停机/开机行为、重连机制与权限
  5. `make test`、`npm test` 16/16、`./scripts/ci-test-db.sh` 全绿
  6. diff 不含 schema 迁移，不改自动调度逻辑
- 验收记录（2026-12-16，第 1 轮）:
  1. `internal/gcp/client.go`：`Client` 接口新增 `StopInstance` / `StartInstance`，共用 `instanceAction` 调用 Compute Engine `instances/{name}/stop|start`；`client_test.go` 的 fake HTTP 验证方法、路径、Authorization 头与错误映射。
  2. `internal/server/cloud_agents.go`：`handleCloudHostPower` 复用给 stop/start，登录 + CSRF + 归属校验 + 仅接受 cloud agent；成功写 `cloud_host_stopped` / `cloud_host_started` 审计并 303 回 `/dashboard`；GCP 失败返回 502，页面只显示通用错误。停机时断开 agent stream，卡片显示离线。
  3. `internal/server/cloud_agents_test.go` 覆盖按钮渲染与 CSRF、成功路径与审计、CSRF 失败 403、GCP 失败 502 不泄露凭证、非 cloud agent 400、未知 agent 404、跨用户 404。
  4. `docs/gcp.md` 新增 Stop and start 章节并更新 Costs and limits。
  5. 风险核对：无 schema 迁移、无自动调度变更；回滚为 revert。未做真实 GCP 调用，由 fake HTTP / fakeGCP 覆盖。
  6. `make test`、`npm test` 16/16、`./scripts/ci-test-db.sh` 全绿（Bob 与 Con 各自复跑）。

## TASK-037 · GitHub-hosted CI fallback

- 状态: Done
- 风险: Medium — 修改 CI 工作流触发与测试脚本 PATH 探测，不改进程运行时代码
- 合入:
- 验收标准:
  1. `.github/workflows/ci.yml` 新增 `ubuntu-latest` hosted job，触发与现有相同（push main、pull_request、workflow_dispatch），权限 `contents: read` 不变
  2. hosted job 步骤依次为 checkout@v4、setup-go（go-version-file: go.mod）、setup-node（Node 24）、`make test`、`npm test`（`CHROME_PATH=/usr/bin/google-chrome`）与 `./scripts/ci-test-db.sh`
  3. 现有 self-hosted job 保留并仅 `workflow_dispatch` 触发，注释说明 runner 未注册前只手动触发、接管后恢复 push/PR
  4. `scripts/ci-test-db.sh` 在 PATH 缺少 PostgreSQL 工具时自动探测 `/usr/lib/postgresql/<ver>/bin`，不依赖 apt install
  5. README 的 Continuous integration 与 Phase status 同步 hosted 兜底、self-hosted 待接管及 TASK-035/036
  6. `make test`、`npm test` 16/16、`./scripts/ci-test-db.sh` 与 `ci.yml` YAML 解析在本地通过
- 验收记录（2026-12-16，第 1 轮）:
  1. `.github/workflows/ci.yml` 新增 `hosted` job（`runs-on: ubuntu-latest`），步骤 checkout@v4 → setup-go@v5（`go-version-file: go.mod`）→ setup-node@v4（Node 24）→ `make test` → `npm test`（`CHROME_PATH=/usr/bin/google-chrome`）→ `./scripts/ci-test-db.sh`；self-hosted `test` job 保留并加 `if: github.event_name == 'workflow_dispatch'` 与单行注释。
  2. PostgreSQL PATH 采用脚本自探测方案：`scripts/ci-test-db.sh` 在 `initdb` 不在 PATH 时按版本倒序探测 `/usr/lib/postgresql/*/bin` 并前置 PATH，本地与 hosted runner 共用同一逻辑，不依赖 workflow 写死版本号。
  3. 本地验证：`make test` 全绿；本机以 root 运行 Chromium 需 `--no-sandbox` 且出口代理/证书需包装脚本，经 wrapper 指向 Playwright Chromium 后 `npm test` 16/16 通过；`sh -n scripts/ci-test-db.sh` 通过，本机无 PostgreSQL 工具（`initdb` 等）未实跑临时库脚本，执行返回缺工具提示；`python3` yaml 解析通过并核对两个 job 触发与 `if` 条件。
  4. 说明：真实 hosted job 需 PR 触发后在 GitHub Actions 上验收，本地通过不等于远端 CI 通过。
  5. 风险核对：仅改 CI 工作流、测试脚本与文档，无运行时/API/schema 变更；回滚为 revert。

## TASK-038 · Workspace dashboard shell with runners and repositories pages

- 状态: Done
- 风险: High — 新增 `repositories.active` 迁移，并改变停用仓库的 job 入队与 runner prepare 判定
- 合入: PR #33
- 验收标准:
  1. `make test`、`go build ./...`、`npm test`（16/16）、`./scripts/ci-test-db.sh` 全绿
  2. 登录后页面使用 workspace shell：侧栏 WORKSPACE（Dashboard、Runners、Repositories、Jobs、Events，云启用时含 Cloud）与 SETTINGS（Agents、Queue、Groups）；保留 `/dashboard#overview|#agents|#queue|#jobs|#groups|#audit` 及启用时 `#cloud`；顶栏有工作区芯片与主题切换；侧栏底部有首字母头像、登录名与 Sign out；折叠按钮切换 `side-collapsed` 并持久化到 `localStorage("labic-sidebar")`；`/login` 无侧栏
  3. `/runners` 未登录 302 到 `/login`；统计卡 Active（started/running）、Registered（总数）、Failed（failed）只统计当前用户未撤销 agent 的 runner，不含其他用户
  4. `/runners` 搜索 `q` 与过滤 `state`（running 含 started/running、configured、stopped、failed）、`source`（user、cloud）、`repository` 生效且 AND 组合，表单保留已选值；每页 10 条，越界页钳制，Previous/Next 保留过滤参数；无结果显示空状态
  5. Runner 卡片含名称、状态 pill、仓库、agent 与来源、labels、更新时间；原生 `<details>` 展开显示详情与清理失败信息；页面无创建 runner 表单
  6. `/repositories` 显示 STEP 1 安装按钮（指向 `/install`）、STEP 2 暂停仓库下拉与 Activate 按钮、仓库表外链 `https://github.com/<full_name>`（`target="_blank" rel="noopener noreferrer"`）与 Active 开关，开关与 `Repository.Active` 一致
  7. `POST /repositories/{id}/active`：未登录跳登录；缺 CSRF 403；非法 id 或 active 值 400；未知或他人仓库 404 且数据不变；成功更新 active、写 `repository_activated` / `repository_paused` 审计并 303 回 `/repositories`；`POST /repositories/activate` 对暂停仓库同样要求登录与 CSRF 并恢复 active=true
  8. 迁移 019 后已有仓库 active=true；`ReplaceRepositories` 重复同步保留 active=false，新仓库 active=true；Memory/Postgres 测试与迁移 001–019 连跑两次通过
  9. 停用仓库收到 queued `workflow_job`：不生成 job，生成原因 `repository is not active` 的 IgnoredJob 与 `job_ignored` 审计；未连接仓库仍为 `repository is not connected`；启用仓库行为不变
  10. 停用仓库调用 runner prepare（自有与 platform agent）返回 403 `repository is not active`；启用仓库行为不变
  11. 样式表保留全部 `--aui-*` 令牌、暗色主题、减少动效与等宽数字；组件区无裸色值、`rgb(` 或 `gradient`；新页面使用 `{{.Brand}}` 与 Labic 自有文案，不出现参考产品名称、域名、图片或原文案
- 验收记录（2026-12-17，第 1 轮，full coverage）:
  1. Con 独立复跑 `go vet ./...`、`go build ./...`、`gofmt -l internal cmd`、`go test -count=1 ./...`、`npm test`（16/16）、`./scripts/ci-test-db.sh` 全部通过；GitHub hosted CI `hosted` job 通过（Go checks、Site tests 16/16、PostgreSQL 临时库测试）。
  2. 验收项 2–7、11 由 `TestWorkspaceShellNavigation`、`TestRunnersPageStatsAndCards`、`TestRunnersSearchFiltersAndPaging`、`TestRepositoriesPageAndActivation`、`TestWorkspacePagesRequireLogin`、`TestDesignTokensAndNoRawColoursInComponents`、`TestDashboardUsesSidebarAndSections`、`TestStylesheetKeepsSidebarResponsive` 覆盖并通过。
  3. 验收项 8 由 `TestMemoryRepositoryActive`、`TestPostgresRepositoryActive`（含迁移默认值与重复同步保留 active=false）及迁移 001–019 连跑两次通过。
  4. 验收项 9 由 `TestInactiveRepositoryIgnoresQueuedJob` 覆盖：停用仓库 queued webhook 不建 job、生成 `repository is not active` IgnoredJob 与 `job_ignored` 审计，启用后恢复建 job。
  5. 验收项 10 由 `TestInactiveRepositoryBlocksRunnerPrepare` 与 `TestInactiveRepositoryBlocksPlatformPrepare` 覆盖：自有与 platform agent 均返回 403 `repository is not active`，启用后 200。
  6. 风险核对：实际 diff 含 schema 迁移 019 与 job 入队/prepare 授权判定变更，与 Amy 声明的 High 一致；回滚 revert 5a1be8d，`active` 列为增量列可不删。
  7. 安全核对：激活接口要求登录 + CSRF，`SetRepositoryActive` 按 user id 作用域过滤，未知/他人仓库 404；模板自动转义，外链带 `rel="noopener noreferrer"`；无凭证或本机路径；新增/修改文件零命中参考源名称、域名或文案。
  8. 已知限制：停用只阻止新的 queued job 与 runner prepare；停用前已入队的 job 不被取消，已注册 runner 不由平台主动注销；export/import 不携带 active 字段，导入后仓库默认 active=true。

## TASK-039 · Cloud credentials page with credential update and on-prem runners

- 状态: Done
- 风险: High — 新增写入并替换加密云凭证的更新接口，并调整 Cloud 管理入口与撤销接口的归属校验顺序
- 合入: PR #34
- 验收标准:
  1. `make test`、`go build ./...`、`go vet ./...`、`npm test`（16/16）、`./scripts/ci-test-db.sh` 全绿
  2. `LABIC_CLOUD_ENABLED=false` 时 `GET /cloud` 为 404 且 Dashboard 侧栏无 Cloud 链接；开启时未登录 `GET /cloud` 302 到 `/login`，登录后 200，侧栏 `href="/cloud"` 且当前页带 `aria-current="page"`
  3. 无账号页面含 `h1` `Cloud credentials`、Google Cloud 卡片（`Not connected` + 链到 `/cloud#gcp-connect` 的 Connect）、五个不支持厂商卡片（AWS、Azure、Oracle Cloud、OpenStack、Vast.ai，各含 `Not available yet` 且无 `<form>`/Connect 按钮）、`Connect Google Cloud` 表单（`action="/cloud/gcp"`、CSRF、完整字段）与 On-prem 空状态文案
  4. 连接后页面显示 `Connected` 徽标、账号 name 与 `project / zone`、`href="/cloud?edit=<id>#gcp-connect"` 的 Update credentials、带 CSRF 的 `/cloud/gcp/<id>/revoke` Disconnect 按钮与 `/cloud/gcp/<id>/hosts` Provision host 表单；默认不渲染连接表单，`?new=1` 时渲染
  5. `GET /cloud?edit=<id>` 表单预填非敏感字段、凭证字段为空且不回显密钥、`action="/cloud/gcp/<id>/update"`；POST 带新凭证时字段与密文都更新、旧明文不在库中、校验一次、写 `cloud_account_updated`、重定向 `/cloud`；凭证留空时保留原密文并用已存密钥校验；校验失败 502 且账号字段与密文不变
  6. 更新接口未登录 302 `/login`、缺 CSRF 403、非法字段 400、未知或他人账号 id 的 GET `?edit=` 与 POST 均 404 且他人账号不变
  7. 断开接口：存在开放 cloud host 时 409；他人账号 404 且不暴露是否有 host；成功撤销写 `cloud_account_revoked` 并重定向 `/cloud`；创建与 provision 成功也重定向 `/cloud`
  8. On-prem 卡片只显示未撤销、`source=user` 且 `LastSeenAt` 在最近一小时内（含恰好一小时边界）的 agent 名称、labels、OS/Arch 与上次在线时间；排除超过一小时、cloud 来源与已撤销 agent；无匹配显示 `No on-prem runners connected in the last hour.`
  9. Dashboard 不再渲染 Cloud accounts 卡片与 `/cloud/gcp` 表单；Agents 卡片 cloud Stop/Start 与其他 dashboard 区块保持；既有 cloud 测试更新 redirect 断言后通过
  10. 组件区仍无裸色值与 `rgb(`/`gradient`；暗色主题与减少动效保留；新增/修改文件与提交信息零命中参考源名称、域名、图片或文案
- 验收记录（2026-12-17，第 1 轮，full coverage）:
  1. Con 独立复跑 `gofmt -l internal cmd`（空）、`go vet ./...`、`go build ./...`、`go test -count=1 ./...`、`npm test`（16/16）、`./scripts/ci-test-db.sh` 全部通过；GitHub hosted CI `hosted` job 通过。
  2. 验收项 2–4 由 `TestCloudPageRequiresLogin`、`TestCloudPageHiddenWhenDisabled`、`TestCloudPageProvidersAndEmptyState`、`TestCloudPageConnectedAccount` 覆盖：开关隐藏/404、五个只读厂商卡片无表单、连接后 Connected 徽标与账号操作齐全。
  3. 验收项 5–6 由 `TestCloudPageEditAndUpdateCredentials`、`TestUpdateCloudAccountErrors` 覆盖：留空保留密文、新密钥加密替换并审计、校验失败 502 不改库、CSRF 403、非法字段 400、未知/他人账号 404。
  4. 验收项 7 由 `TestDisconnectOwnershipAndCloudRedirects` 覆盖：他人账号 404（不暴露是否存在 host）、开放 host 409、撤销审计与 `/cloud` 重定向。
  5. 验收项 8 由 `TestOnPremRunnersCard` 与空状态测试覆盖：一小时边界包含、旧/云/已撤销主机排除。
  6. 验收项 9 由既有 cloud 测试与 `TestWorkspaceShellNavigation` 覆盖；Dashboard 不再渲染 Cloud accounts 卡片。
  7. 验收项 10 由 `TestDesignTokensAndNoRawColoursInComponents` 与 diff 扫描覆盖：无裸色值、无本机路径/参考源名称/文案。
  8. 风险核对：实际 diff 新增加密凭据更新接口与撤销归属校验顺序调整，与 High 定级一致；无迁移，回滚 revert 即可。
  9. 已知限制：仅 Google Cloud 有适配器，其余厂商为只读占位；更新账号 project/zone 只影响后续 provision；真实 GCP 调用仍由 fake GCP 桩覆盖。
