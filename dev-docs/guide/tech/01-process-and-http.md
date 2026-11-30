# 进程与 HTTP

## 要解决什么

一个进程里同时跑 HTTP、发件箱、生成 worker 和媒体 worker。慢请求或大请求体不能占住连接；成功响应要让现有前端按 Java 的字段判断。

## 在哪里

- 进程装配：`cmd/server/main.go`
- 路由：`internal/httpapi/router.go`
- 响应：`internal/httpapi/result.go` 的 `WriteOK`
- 请求体上限：`internal/httpapi/body_limit.go`

`http.Server` 设置了 `ReadHeaderTimeout` 5 秒、`ReadTimeout` 60 秒、`WriteTimeout` 60 秒、`IdleTimeout` 120 秒。路由最外层用 `http.MaxBytesReader`，默认 8MiB。超过上限时解码失败，接口返回 400「请求体无效」。

请求体解码统一走 `decodeJSON`：开启 `dec.UseNumber()` 保留 `map[string]any` 里 64 位整数 ID 精度，并拒绝尾部多余 JSON 片段。分页参数 `queryInt` 遇非整数直接返回 400，不静默回退默认值；`Authorization` 头的 `Bearer ` 前缀解析大小写不敏感。

成功响应是 `{code:0, msg:"success", data}`。Java `CommonResult.success` 的 `msg` 是 `success`。错误仍走 `apperr`，HTTP 状态和 `code` 分开。

进程日志统一用 `log/slog`（`internal/logging`），访问日志中间件 `AccessLog` 只记录 `Method + Path`（不记录 QueryString，避免 `?access_token=` 泄露），并透传或生成 `X-Request-ID`。

## 和 Java 的对应

Java 用 Spring MVC 的容器超时和 `CommonResult`。Go 没有照搬 Tomcat 的全部配置，只把缺超时、缺请求体上限、成功文案写成 `ok` 这三处补上。

## 不要这样做

不要在 handler 里再包一层不同的成功文案。前端和测试都认 `msg=success`。
