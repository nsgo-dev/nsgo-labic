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

## TASK-012 · Phase 5B: agent fleet inventory, long connection, labels and groups

- 状态: Done
- 风险: High — 数据库迁移、新增公开 WebSocket 与机器鉴权端点、agent 协议扩展、两个新依赖
- 合入: PR #3
- 验收记录（2026-12-14，第 1 轮）:
  1. `make test` 8 个包全绿；`npm test` 16/16；`make test-db` 在全新库上 001–006 连跑两次通过。
  2. 无 token / 伪造 token / 已撤销机器：specs、telemetry、stream 均 401 且不写库；enroll 与心跳共享同一失败预算。
  3. 9 KB body → 413；负数、cpu>100、未知 OS → 400，且不写库。
  4. 同机 5s 内二次 telemetry → 429，存储保持第一次的值。
  5. 单 IP 失败预算耗尽 → 429，换地址的合法请求成功，窗口后恢复；运行时实测 401×10 → 429。
  6. WS 单机、全局、单 IP 上限拒绝新连接，已建立的连接不受影响。
  7. 客户端发送超过 4 KiB 的消息 → 该连接被关闭，进程与其它连接正常。
  8. 关服时全部 WS 1s 内关闭、进程退出；不回 pong 的死连接 60s 内回收。
  9. 100 并发伪造 WS + 100 伪造 POST 烟测：全部 4xx、无 panic、`/healthz` 200、限速表有界。
  10. 标签纯函数：amd64/8GiB→x86,8g；arm64/16GiB→arm,16g；12GiB→8g；<4GiB 无内存标签；darwin→macos。分组建/改/退、重名拒绝、跨账号 404、缺 CSRF 403 均通过。
  11. agent 单测：specs 恰好一次、telemetry 按间隔上报、断开后退避重连、`--mem-type/--disk-type` 原样上报；本机真实采集冒烟通过（内存/磁盘 >0、cpu ∈ [0,100]）。
  12. 本地联调（Postgres + platform + agent）：dashboard 显示 online、darwin/arm64、8 线程、CPU/内存/磁盘用量、macos/arm/16g 标签、分组与上报时间；长连接跨过 30s 服务端写超时且无重连；伪造 token 洪泛后 `/healthz` 仍 200、agent 保持在线，窗口后恢复。
- 验收标准:
  1. `make test`（vet + go test）与 `npm test` 16/16 全绿；`make test-db` 全新库 001–006 连跑两次通过
  2. specs / telemetry / WS 在无 token、伪造 token、已撤销机器三种情况下均 401，不升级、不写库
  3. POST body 超 8 KiB → 413 且不写库；非 JSON、负数、cpu>100 → 400 且不写库
  4. 单机器 5s 内第二次 telemetry → 429，存储保持第一次的值
  5. 同一 IP 每分钟失败 10 次后第 11 次 → 429；换 IP 的合法请求仍成功；窗口后恢复
  6. WS 连接上限：同机器第 3 条、超全局上限、超单 IP 上限 → 被拒；已建立的连接不受影响
  7. WS 发送超过 4 KiB 的消息 → 该连接被正常关闭，进程存活，其他连接正常
  8. 客户端不回 pong → 60s 内服务端关闭；关服时全部 WS 1s 内关闭，进程 2s 内退出
  9. 攻击烟测：并发 100 个随机 token 的 WS 升级 + 100 个伪造 token 的 POST → 全部 4xx、无 panic、`/healthz` 仍 200、结束后连接与限速表回落到基线
  10. 功能：specs 幂等覆盖；dashboard 渲染与存储一致；标签纯函数单测覆盖 x86/arm、8g/16g、12GiB→8g、<4GiB 无标签；分组建/改/退、重名拒绝、跨账号组 404、缺 CSRF 拒绝
  11. agent：假控制面断言 specs 恰好一次、telemetry 60s 节奏、断开后带抖动退避重连、`--mem-type/--disk-type` 原样上报；本机真实采集冒烟断言内存/磁盘 >0、cpu 在 [0,100]
  12. 本地联调：Postgres + platform + agent 三进程起在本机，agent 显示 online、规格完整、约 1 分钟后用量刷新、标签与分组可见；命令写入 README 并附证据
