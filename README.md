# llm-sanitize-proxy

轻量级 LLM 反向代理网关，核心能力是在请求发给上游大模型**之前**对敏感信息（手机号、身份证、邮箱、API Key 等）做字符串脱敏，并在响应返回**之后**尽力还原原文。支持 OpenAI 兼容协议与 SSE 流式透传。

> 本项目基于 [yatesdr/go-llm-proxy](https://github.com/yatesdr/go-llm-proxy) 二次开发，剥离了协议翻译、文档处理、Web 搜索、Bedrock/Anthropic 适配、用量看板等重功能，只保留**透明转发 + SSE 流 + PII 脱敏**这一条链路，做一个真正轻量的网关。

## 为什么需要它

把用户的手机号、身份证、密钥直接送给第三方大模型，存在合规与泄密风险。本网关在中间层做"进前脱敏、出后还原"：

```
客户端 ──请求(含真值)──> [代理: 真值→假值] ──> 上游 LLM 只看到假值
        │
        └──<── [代理: 假值→真值 | 尽力还原] <── 上游响应(含假值)
```

- LLM 永远看不到真值
- 真值不进上游日志
- 模型拿到的是同格式的假数据，不影响理解语义

## 特性

- 纯 Go 单二进制，几十 MB 内存
- OpenAI 兼容协议透明转发（`/v1/chat/completions`、`/v1/embeddings` 等）
- SSE 流式透传 + 跨 chunk 边界的脱敏还原
- 基于正则的强匹配规则，配置驱动，零外部依赖
- 请求体全字段扫描（messages、tool_calls arguments 全覆盖）
- API Key 认证 + 模型级白名单
- 配置热加载（改 `config.yaml` 自动生效）

## 快速开始

```bash
go build -o llm-sanitize-proxy .
cp config.yaml.example config.yaml   # 编辑 upstream 与 keys
./llm-sanitize-proxy -config config.yaml
```

测试脱敏（假定上游是 new-api，且配置了 `gpt-5.6-luna` 模型）：

```bash
curl -X POST http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-change-me" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-5.6-luna",
    "messages": [
      {"role": "user", "content": "帮我记录一下 13800138000 这个号码"}
    ]
  }'
```

请求到达上游前，`13800138000` 已被替换为 `{phone_xxxx}`；响应里若出现该占位符，网关会还原成真值。

## 配置

见 `config.yaml.example`。核心三块：

```yaml
listen: ":8080"

models:
  - name: gpt-5.6-luna
    backends:
      - url: http://127.0.0.1:3000/v1
        api_key: sk-upstream-key

keys:
  - key: sk-change-me
    name: admin

sanitize:
  enabled: true
  rules:
    - name: phone
      pattern: '1[3-9]\d{9}'
    - name: idcard
      pattern: '\d{17}[\dXx]'
    - name: email
      pattern: '[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}'
```

## 脱敏机制说明

| 环节 | 行为 |
|------|------|
| 请求进入 | 遍历请求体所有字符串，命中规则 → 替换为 `{name_随机hex}` 或配置的固定 `replace` |
| 请求 → LLM | 上游只看到假值 |
| 响应返回 | 非流式：全文还原；流式：逐 chunk 还原，带跨 chunk 尾缓冲 |
| 还原失败 | 不报错，原样透传（尽力而为，不影响客户端） |

⚠️ **边界**：还原只对"原样重现的占位符"生效。若模型改写了占位符（如格式调整），还原会失败，这是符合预期的——要执行的真值应该走占位符注入而非让它流经 LLM。

## 与上游项目的关系

- **基于**：[yatesdr/go-llm-proxy](https://github.com/yatesdr/go-llm-proxy)（MIT License，Copyright (c) 2024-2026 Derek Yates）
- **保留**：配置加载/热更新骨架、认证中间件、HTTP 客户端安全参数、OpenAI 透传与 SSE 处理思路
- **剥离**：Anthropic/Bedrock 协议翻译、文档处理（PDF/OCR）、Web 搜索、MCP、Qdrant、用量看板、负载均衡、健康探测
- **新增**：`internal/sanitize` PII 脱敏包、请求/响应双向重写、跨 chunk 还原

原项目 LICENSE 保留在本仓库 `LICENSE` 文件中。

## License

MIT —— 原始版权声明见 `LICENSE`。
