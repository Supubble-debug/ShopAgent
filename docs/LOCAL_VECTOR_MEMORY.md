# Mac 本地文本向量与内存测试

## 为什么只改 true 不够

`vector.enabled` 来自 Nacos，后端只在启动时读取它并创建向量客户端。还需要可用的向量服务、embedding 接口及密钥、同一模型生成的完整索引。基础本机配置的 `BOOTSTRAP_VECTOR_INDEX=false` 也需要由本地启动方案覆盖。

本机没有 Docker 或 Milvus Standalone。新增的可选方案采用 **Milvus Lite 2.5.1 + 本机 REST 适配服务**，适配现有 Go 客户端使用的六个接口。它使用真实 Milvus Lite 的 FLAT/COSINE 检索，监听 `127.0.0.1:19530`，使用项目内随机 token。本机不加载 embedding 模型，真实文本向量由已配置的云端接口生成。此方案的内存数据不能代表 Docker 虚拟机、etcd 和完整 Milvus Standalone。

## 2026-11-06 已完成的验证

- 云端接口已用固定的非业务测试句验证：`text-embedding-v4`，返回 1024 维。
- 本地适配服务已验证：鉴权、建集合、幂等 upsert、维度不匹配拒绝、余弦 TopK、统计及重启持久化。
- Go 的 `src/rag` 测试通过，API 构建通过；新增 `BOOTSTRAP_IMAGE_VECTOR_INDEX` 启动选项，默认保留原行为，本地文本方案显式关闭图片初始化。
- 用户明确授权后，已通过现有阿里云 DashScope 接口为 **301 件商品、1976 条知识片段**生成真实 embedding；两个集合均为 1024 维、COSINE、Loaded，行数与 MySQL 对应记录完全一致。当前 `vector.enabled=true`，本地启用标记已保存。
- 4 次串行与 12 次 3 路短并发 RAG 请求的实际向量通道均成功执行；商品检索也实际访问商品向量集合。部分查询的候选在现有 0.58 分数阈值下为零，此时仍可由关键词通道返回结果；本次验证的是链路和内存，不证明召回质量已优化。
- 连续写配置曾因 Nacos 缓存刷新延迟覆盖先前修改，现已逐项等待持久化并校验整组配置；服务状态脚本的向量内存统计也已修正为只计入实际子进程。

### 真实资料的完整测量

| 阶段 | 项目服务合计 RSS（MiB） | 向量服务进程树最高 RSS（MiB） |
| --- | ---: | ---: |
| 关键词基线 | 平均 765.4 | 0 |
| 初始化全部真实索引 | 采样最高 1034.5 | 215.9 |
| 索引就绪后空闲 | 平均 455.0 | 69.5 |
| 串行检索 | 采样最高 693.4 | 74.7 |
| 3 路并发检索 | 采样最高 713.1 | 74.8 |
| 测试结束后空闲 | 平均 718.4 | 75.9 |

真实测量期间 swap 保持约 312.69MiB，没有新增；系统报告的内存空闲比例最低约 47%。随后已验证完整项目重启：0.4 秒左右加载现有两个文本集合，没有新 upsert，重启后向量查询仍成功；该次冷启动后服务 RSS 观测约 1193MiB（约 1.17GiB），swap 仍未增加。重启检查记录在报告的 `restart_check` 中。

RSS 受 macOS 压缩和其他应用活动影响，不能用“空闲减基线”推断精确新增内存。服务合计不包括浏览器、测试驱动与系统缓存，完整压力测试约 2 秒采样，不等于整机占用或进程物理 footprint。

原始结果：[完整真实测试](../outputs/vector-memory-20261106/report.json)。本地文本向量保持启用，会随项目启动和停止。图片向量没有初始化，原有 `/admin/vector/status` 仍尝试检查图片集合，因此可能同时返回该可选集合不存在的 `error`；两个文本集合的 `ready=true`、行数和实际检索通道已单独验证。

### 较早的完全离线容量测量

已完成完全离线的容量测试：本机生成 301 条商品测试向量和 1976 条知识测试向量，每条 1024 维，执行 70 次 Top40 搜索，包括 3 路短并发。测试不读取商品描述或知识内容，不请求云端模型，**不能用于证明真实 RAG 召回质量**。

| 阶段 | 现有服务 + 测试向量服务 RSS（MiB） | 向量服务进程树 RSS（MiB） |
| --- | ---: | ---: |
| 关键词基础服务 | 平均 493.4 | 0 |
| 空向量库 | 平均 595.6 | 最高 102.1 |
| 索引初始化 | 采样最高 862.4 | 最高 370.0 |
| 已加载全部向量，空闲 | 平均 862.7 | 最高 370.3 |
| 3 路并发搜索 | 采样最高 865.4 | 最高 372.6 |

RSS 包含 Python 和 Milvus 的原生子进程；不包括测试驱动、浏览器、操作系统缓存或其他应用，不等于进程物理 footprint 或整机已用内存。离线测试采样间隔约 0.5 秒。该次测试前后 swap 均为约 320.69MiB，没有新增交换空间；离线测试服务结束后已停止。

原始记录：[空库测试](../outputs/vector-memory-20261106/idle-report.json)、[离线容量测试](../outputs/vector-memory-20261106/capacity-report.json)。

## 完整真实资料测试的操作

以下启用操作会将当前商品描述和知识片段提交至 `embedding.base_url` 指定的服务，当前为 `https://dashscope.aliyuncs.com/compatible-mode/v1/embeddings`，用于生成向量。Go 的索引输入不查询用户表、订单或聊天记录。本次用户已明确授权并完成这一初始化。当前两个集合已建立，正常重启会复用现有索引。

```bash
cd /Applications/Supubble/ShopAgent
bash scripts/vector-local.sh setup
bash scripts/vector-local.sh probe
bash scripts/vector-local.sh enable
bash scripts/vector-local.sh status
```

`setup` 使用项目内 Python 环境及固定依赖。`enable` 保存原配置到 `.local/data/vector-local/config-before-enable.json`（权限 600），写入本地服务 token 和 embedding 配置，创建本地启用标记，再重启项目。它会明确复用已配置的千问密钥，避免仅在 `ai.qwen.api_key` 中有密钥、embedding 客户端却读取不到的情况。不会打印密钥。首次初始化是异步操作，需要等待 `status` 中两份文本集合及 `ready` 状态就绪。

恢复启用前的配置并停止向量服务：

```bash
bash scripts/vector-local.sh disable
```

向量数据保留在 `.local/data/vector-local/`；启用时随 `scripts/dev.sh start` 启动，随 `scripts/dev.sh stop` 停止。`dev.sh status` 的 vector 项包含原生子进程内存。切换 embedding 模型或维度需要重建相应索引，不能混用。

从关闭向量的基础模式执行真实资料完整测量：

```bash
bash scripts/vector-local.sh test
```

该命令会记录关键词基线、初始化、空闲、串行及 3 路 RAG 检索，验证实际向量通道和完整行数。成功后保留向量启用；失败时尝试恢复原配置。首次索引或重建仍会进行上述云端资料提交；已存在完整索引时会复用它们。

重复完全离线的容量测试，无需启用后端向量开关：

```bash
OMP_NUM_THREADS=2 OPENBLAS_NUM_THREADS=2 VECLIB_MAXIMUM_THREADS=2 \
  .local/tools/vector-venv/bin/python scripts/test-vector-capacity.py
```

离线测试独占本机 19530 端口，不能与正在运行的向量服务同时执行；测试数据位于独立的 `.local/data/vector-capacity-test/`。
