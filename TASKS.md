# TASKS

## TASK-001 · Product landing page

- 状态: In Progress
- 风险: Medium — 新目录、纯静态单页，无 CI/认证/数据/删除操作；内容对外发布，需逐条核对文案声明
- 关联 PR: 暂无远端，Con 本地合入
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
