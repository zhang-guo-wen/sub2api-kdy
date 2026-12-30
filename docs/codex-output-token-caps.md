# Codex 模型清单的可选输出上限

> 变更日期：2026-12-30
>
> 适用基线：`arcuchi/custom` 的 sub2api `2.5.58`（定制起点 `9dd7bca4465ef66ae4a32a0fd2cffe51795ff833`）
>
> 实现提交：`7dfcd7f0a48a05f4c29edb4b331dd592e451186e`

## 1. 背景

DSH 新式账号插件请求 `/v1/models?client_version=...` 时，sub2api 返回的是内部生成的 Codex 模型清单。插件会读取每行的 `context_window`、`max_context_window` 和 `max_output_tokens`，并把网关声明的输出上限纳入模型能力。

基线版的 `configuredCodexModelDescriptor` 没有输出 `max_output_tokens`。因此，即使运营目录为公开模型档位声明了较小的输出上限，普通模型列表的元数据补全也不会改变 Codex 清单；DSH 仍会采用 CRM 中较大的输出声明。

旧版 DSH 的自动压缩压力线为：

```text
threshold = floor(min(W × 0.8, W − O − 65,536))
```

其中 `W` 是上下文窗口，`O` 是请求声明的输出上限。以 `think` 的 `W = 500,000`、`O = 393,216` 为例，压力线只有 `41,248`。模型实际每步可能只输出几百 token，但容量判断仍按完整输出上限预留，导致很短的对话也反复触发摘要，一次压力检查还可能连续重试两次。

## 2. 本次变更

新增一个**按部署显式启用的环境变量**：

```text
SUB2API_CODEX_OUTPUT_TOKEN_CAPS=think=131072,max=131072
```

格式是逗号分隔的 `公开模型ID=正整数`。代码位置：

- `backend/internal/service/codex_output_caps.go`：解析部署策略并应用到描述符。
- `backend/internal/service/openai_codex_models_service.go`：
  - `configuredCodexModelDescriptor` 增加 `MaxOutputTokens int64`，JSON 字段为 `max_output_tokens`，使用 `omitempty`。
  - 构造描述符后按模型 ID 应用部署上限。
  - 公开别名映射到上游模型名时，在最终写入公开 `slug` 后再应用一次。因此配置匹配的是 `/v1/models` 对外公开的 `think` / `max`，不是仅匹配其背后的上游模型名。
- `backend/internal/service/codex_output_caps_test.go`：覆盖 opt-in、非法值、映射别名及未配置模型不新增字段。

行为约定：

1. **不配置就不改变**：环境变量为空、未列出该模型，或值不是正整数时，不写 `max_output_tokens`。
2. **标准字段**：读取方使用模型清单的标准 `max_output_tokens`。不读取该字段的客户端会忽略它，不需要私有协议。
3. **只约束明确列出的公开 ID**：当前配置只约束 `think` 和 `max`；`fast` 以及直接上游 ID 不写这个部署上限。
4. **这是运营侧的生成策略上限**，不是上游厂商公布的理论最大输出，也不改变路由、计费、上下文窗口或模型映射。
5. **只改服务端生成的 Codex 清单**。直接透传上游的清单不会被此逻辑重写。

输出上限包含提供方计入的隐藏推理和最终回复。设置得过低可能在很长的推理或代码生成任务上提前结束；调整前应先用业务样本验证。

## 3. 部署方式

本变量是**单个 sub2api 实例**的策略，不随上游仓库分发。部署步骤：

1. 用带 `-tags embed` 的方式构建该分支的 Linux 二进制，并校验产物哈希。
2. 备份原二进制、环境文件、systemd unit 和发布信息。
3. 在该实例的 `sub2api` 环境文件中设置：

   ```text
   SUB2API_CODEX_OUTPUT_TOKEN_CAPS=think=131072,max=131072
   ```

4. 重启该实例的 `sub2api` 服务。环境变量只在进程启动时读取。
5. 确认服务健康、嵌入前端根页为 HTML、清单实际返回值正确。

上线验收应以真实用户 Key 请求：

```text
GET /v1/models?client_version=0.146.0
Authorization: Bearer <用户的 API Key>
```

检查 `models[]` 中：

- `think`：`max_output_tokens = 131072`
- `max`：`max_output_tokens = 131072`
- `fast`：没有新增该字段

不要用管理员 JWT 代替用户 API Key 验证普通模型目录。

## 4. 对旧版 DSH 的效果

以线上公开档位当时的元数据为例：

| 路由 | 上下文窗口 `W` | 旧声明 `O` | 旧压力线 | 网关改为 `O = 131072` 后的旧版压力线 |
|---|---:|---:|---:|---:|
| `think` → `gpt-6.2-sol` | 500,000 | 393,216 | 41,248 | 303,392 |
| `max` → `gpt-6.3-astra` | 272,000 | 393,216 | 预算不足 | 75,392 |

因此，旧版 DSH 使用刷新后的网关能力，可以明显减少自动摘要频率。

生效有客户端条件：

- 用户要使用读取网关模型能力的账号插件版本。
- 刷新账号模型配置后，插件才会重新读取网关目录。
- **已存在的会话**保留其持久化的请求头 `maxTokens`；新清单不会回写旧会话。验收必须新开会话。
- 输出上限降低不等于维持小上下文。旧版公式下，声明输出上限越小，允许在压缩前累积的上下文越大；主请求输入可能变长，可能进入长上下文计费区间。

## 5. 与新版 DSH 的关系

DSH 的 `@deepseek-ai/dsh-compaction-basic` 已调整压缩规则。以截至 2026-12-30 的 `GitHub/master`（`0.4.1-alpha.1`）为准，默认压力线为：

```text
threshold = floor(min(W × 0.9, W − 32,768))
```

默认不再从压力线扣除输出上限 `O`。按同一公开窗口计算：

| 路由 | 默认窗口比例项 | 默认余量项 | 最新版默认压力线 |
|---|---:|---:|---:|
| `think`，`W = 500,000` | 450,000 | 467,232 | 450,000 |
| `max`，`W = 272,000` | 244,800 | 239,232 | 239,232 |

结论：

- 新版 DSH 从根因上降低了因巨大输出预留而过早、反复压缩的问题，对所有模型生效，不只 GPT。
- 在新版公式下，本补丁配置的 `O = 131072` 不改变上述压力线；它仍通过标准能力约束实际输出，但不是新版降频的主要原因。
- 该字段是标准模型元数据，不修改 DSH 的压缩配置，也不要求 DSH 使用私有扩展，因此与新版压缩算法没有已知冲突。
- 新版默认压缩更晚，主请求可能保留更多上下文；是否更省钱取决于输入单价、缓存、长上下文加价与摘要次数，不能只看摘要次数下降。

## 6. 后续处理与维护责任

### DSH 升级

- DSH 升级不会覆盖 sub2api 二进制或实例环境变量。
- 已升级到新压缩规则的客户端，即使网关不返回较低输出上限，也会使用新压力线；旧会话和旧进程仍需重启/升级并新开会话。
- 新版即使继续读取本字段，也只把它当实际输出预算，不会恢复旧的扣除逻辑。
- 不要再把本文旧版的调参值（例如 `thresholdRatio: 0.128`、`headroomTokens: 40960`）套到新版 DSH；那会覆盖新版默认值，重新把触发线压低。本次网关变更没有写入任何 DSH 压缩覆盖配置。

### sub2api 升级

- 这是定制分支补丁，不是上游标准功能。换回标准二进制后，该环境变量会被忽略，Codex 清单不再由本补丁写入上限。
- 升级 sub2api 时应把实现提交 `7dfcd7f0a4` 变基或回合到新的 `arcuchi/custom` 基线，重新运行单测、构建并部署；不要假定二进制升级会保留本补丁。
- 回滚到备份的标准二进制并移除变量后，行为恢复为升级前；旧版 DSH 可能重新出现频繁摘要。

### 新增模型或调整档位

- 只新增普通模型：不需要修改本功能，也不会自动给新模型加上限。
- 需要约束新的公开档位 ID：把 `新ID=正整数` 加进环境变量并重启实例。
- 上游模型改名但公开档位 ID 不变：不需要修改，代码按最终公开 ID 匹配。
- 调整现有档位额度：只改环境变量对应数值并重启。删除某个键即停止为该模型写入字段。
- 等全部在用的账号插件都升级到能从新规则受益的版本后，如不再需要额外限制最大生成输出，可以移除变量并切回标准 sub2api，以降低定制维护成本。保留补丁则同时保留实际输出上限策略。

## 7. 验证记录与命令

本地已执行：

```text
go test -tags=unit ./internal/service -run '^Test(CodexOutputTokenCapsAreOptInPerPublicSlug|CodexManifestAppliesOutputCapToMappedPublicAlias)$' -count=1
go test -tags=unit ./internal/service -run '^(TestCodexOutputTokenCapsAreOptInPerPublicSlug|TestCodexManifestAppliesOutputCapToMappedPublicAlias|TestBuildCodexModelsManifestForGroup.*|TestBuildGroupConfiguredCodexModelsManifest.*|TestMergeGroupConfiguredCodexModels.*)$' -count=1
python tools/check_sensitive.py
python tools/check_sensitive.py --all
```

线上验收（2026-12-30）：新进程健康；根页返回 `200 text/html`；真实用户 Key 请求带 `client_version` 的模型清单返回 `think/max` 的 `max_output_tokens = 131072`，`fast` 无该字段。原二进制、环境文件、unit 和发布信息在上线实例的私有备份目录保留，供回滚。
