---
name: git-commit
description: 根据用户提供或本地 Git diff 生成中文 Gitmoji + Conventional Commits 提交信息。适用于生成、拟定或润色提交信息，不因普通代码修改自动触发，也不授权暂存、提交或推送。
---

# Git 提交信息

深入分析 diff，提取变更的核心逻辑、业务意图与工程价值，按中文 Gitmoji + Conventional Commits 格式输出提交信息。

## 范围与输入

- 本 skill 负责提交信息文本，不执行 `git add`、`git commit`、推送或改写历史。实际 Git 操作需用户另行明确授权，并遵循项目与运行环境约束。
- 用户提供了 diff 或明确指定文件、提交范围时，以该输入为准，不混入无关改动。
- 需要从本地仓库取得 diff 时先检查 `git status --short`。为待提交内容生成信息，优先分析 `git diff --cached`；没有暂存改动时再分析用户指定的工作区 diff。
- 未跟踪文件不会自动出现在 diff 中，仅按用户指定范围读取并纳入；不能把用户原有修改默认算成本次变更。
- 没有有效 diff 或存在影响归类的关键歧义时，先获取缺失信息，不凭文件名、提交历史或猜测编造意图。

## Workflow

1. **分析意图**：阅读实际 diff，识别修复的问题、新增的业务能力或结构优化；必要时查看相关上下文，不把 `if/else` 翻译成摘要。
2. **提炼摘要**：用一句话概括核心变更，表达业务意图或工程价值，而非罗列文件名。
3. **归类分类**：从下表选择最贴切的 Type 与 Emoji，scope 使用实际受影响的模块、组件或架构层。
4. **按需展开**：仅当逻辑复杂时，提炼 1–3 点核心变动作为正文，重点解释 Why 与 What。
5. **格式化输出**：检查字段长度、中文表达、空行、独立变更拆分与页脚，再输出纯提交信息。

## Type 与 Gitmoji

Gitmoji 只表达变更意图，不规定 Conventional Commits 的 Type。先按变更性质选择标准 Type，再从 Gitmoji 语义表选择最贴切的 Emoji；两者不要机械一一对应。

### Conventional Commits Type

只使用常规分类：`feat`、`fix`、`refactor`、`perf`、`style`、`build`、`ci`、`chore`、`docs`、`test`、`revert`。依赖变更使用 `build`，安全问题修复使用 `fix`，不因 Emoji 名称创造额外 Type。

### Gitmoji 语义表

以下语义以 [gitmoji.js.org](https://gitmoji.js.org/) 为准；同一 Type 可以使用不同 Emoji，同一 Emoji 也应结合实际变更选择 Type。

| Emoji | Gitmoji 语义 | 常见 Type |
| --- | --- | --- |
| 🎨 | 结构改进或格式化代码 | `style` / `refactor` |
| ⚡️ | 性能改善 | `perf` |
| 🔥 | 删除代码或文件 | `refactor` / `chore` |
| 🐛 | 修复 BUG | `fix` |
| 🚑️ | 重大热修复 | `fix` |
| ✨ | 引入新特性 | `feat` |
| 📝 | 编写文档 | `docs` |
| 🚀 | 部署相关 | `ci` / `build` |
| 💄 | 更新界面与样式文件 | `style` |
| 🎉 | 创世提交 | `chore` |
| ✅ | 更新测试 | `test` |
| 🔒️ | 修复安全问题 | `fix` |
| 🍎 | 修复 Apple 系统问题 | `fix` |
| 🐧 | 修复 Linux 系统问题 | `fix` |
| 🏁 | 修复 Windows 系统问题 | `fix` |
| 🤖 | 修复 Android 系统问题 | `fix` |
| 🍏 | 修复 iOS 系统问题 | `fix` |
| 🔖 | 发布或版本标签 | `chore` / `build` |
| 🚨 | 消除 linter 警告 | `fix` / `style` |
| 🚧 | 进行中的工作 | `chore` |
| 💚 | 修复 CI 构建 | `ci` / `fix` |
| ⬇️ | 降级依赖 | `build` |
| ⬆️ | 升级依赖 | `build` |
| 📌 | 固定依赖版本 | `build` |
| 👷 | 添加 CI 构建系统 | `ci` |
| 📈 | 添加分析或跟踪代码 | `feat` |
| ♻️ | 代码重构 | `refactor` |
| 🐳 | Docker 容器相关 | `build` |
| ➕ | 添加依赖 | `build` |
| ➖ | 删除依赖 | `build` |
| 🔧 | 改变配置文件 | `chore` / `build` |
| 🌐 | 国际化与本地化 | `feat` / `fix` |
| ✏️ | 修正拼写错误 | `docs` / `fix` |
| ⏪ | 回滚改动 | `revert` |
| 🔀 | 合并分支 | `chore` |
| 📦 | 更新编译后的文件或包 | `build` |
| 👽 | 因外部 API 变动更新代码 | `fix` / `refactor` |
| 🚚 | 移动或重命名文件 | `refactor` |
| 📄 | 添加或更新许可证 | `docs` |
| 💥 | 引入破坏性改动 | 按实际 Type 选择 |
| 🍱 | 添加或更新静态资源 | `feat` / `chore` |
| 👌 | 代码审核后更新代码 | 按实际 Type 选择 |
| ♿️ | 改进可访问性 | `feat` / `fix` |
| 💡 | 为源代码添加文档 | `docs` |
| 💬 | 更新文本和字面 | `docs` / `fix` |
| 🗃 | 数据库相关改动 | `feat` / `fix` / `build` |
| 🔊 | 添加日志 | `feat` / `chore` |
| 🔇 | 删除日志 | `refactor` / `chore` |
| 👥 | 添加贡献者 | `chore` |
| 🚸 | 改进用户体验或可用性 | `feat` / `fix` |
| 🏗 | 架构改动 | `refactor` |
| 📱 | 响应式设计相关 | `feat` / `style` |
| 🤡 | 模拟相关 | `test` |
| 🥚 | 添加彩蛋 | `feat` |
| 🙈 | 添加或更新 `.gitignore` | `chore` |
| 📸 | 添加或更新快照 | `test` |
| ⚗ | 研究新事物 | `chore` |
| 🔍 | 改进搜索引擎优化 | `feat` / `chore` |
| ☸️ | Kubernetes 相关工作 | `build` / `ci` |
| 🏷️ | 添加或更新类型 | `feat` / `fix` / `refactor` |

## 格式与字段

```text
<emoji> <type>(<scope>): <description>

[optional body]

[optional footer]
```

- **标题**：Emoji 与 Type 之间、冒号之后各留一个半角空格。scope 可省略，省略时不保留空括号：`<emoji> <type>: <description>`。
- **description**：必填，使用中文祈使句，如“新增”而非“新增了”；严格不超过 72 个字符，结尾不加任何标点。此上限针对 description，而不是整个标题。
- **body**：可选，仅复杂变更提供；使用 Markdown `-` 列表，每行不超过 150 个字符。不要为了凑正文重复标题或逐行复述代码。
- **footer**：可选，只引用真实 Issue，如 `Closes: #123`、`Fixes: #456`；破坏性变更必须以 `BREAKING CHANGE:` 开头，并详细说明升级迁移方案，不能只用标题中的 `!` 替代页脚。
- **语言**：description、body 和说明性 footer 使用中文。技术术语保持英文原写，中英文之间留一个半角空格；`Closes:`、`Fixes:`、`BREAKING CHANGE:` 等协议标记保持原样。
- **空行**：标题与正文、正文与页脚之间各留一个空行；没有正文时标题与页脚之间留一个空行。省略不存在的部分，不输出占位符或无意义尾部空行。

## 拆分与输出

- 如果 diff 明显包含多个互不相关的变更逻辑，输出多个独立提交信息，各自遵循完整格式，消息之间使用两个空行分隔，即三个换行符。
- 与同一功能或修复直接相关的测试、必要依赖和文档不机械拆分；判断依据是逻辑关联，而不是文件数量或类型。
- 成功生成提交信息时，**仅输出提交信息文本本身**，不加问候语、解释、引言、标签或 Markdown 代码块。
- 纯文本输出约束仅适用于提交信息交付，不影响无有效 diff 时的必要澄清，也不约束其他任务的正常沟通。
