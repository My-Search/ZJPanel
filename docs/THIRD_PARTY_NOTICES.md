# 第三方组件许可

本项目自身代码的许可见仓库根目录（如无 LICENSE 文件，则以仓库说明为准）。
以下第三方组件随产物分发，按其各自许可要求列出。

---

## Coraza 与 OWASP Core Rule Set（WAF）

- [Coraza v3.9.0](https://github.com/corazawaf/coraza) — Copyright 2021 Juan Pablo Tosso。判定引擎，Apache License 2.0。
- [coraza-coreruleset v4.25.0](https://github.com/corazawaf/coraza-coreruleset) 与 [OWASP CRS](https://coreruleset.org/) — Copyright 2025 OWASP CRS project。内嵌规则与推荐配置，Apache License 2.0。
- 发行镜像 `/app/licenses/waf/` 携带以上三个组件的原始许可文本。管理员另行安装的规则包以对应发行方许可为准。
- Alpine `nginx-mod-http-lua` 使用 [lua-nginx-module](https://github.com/openresty/lua-nginx-module)（BSD-2-Clause），由发行版包管理器安装。

## Wintun（Windows TUN 驱动）

- 用途：Windows 平台的组网三层隧道需要 TUN 网卡，Wintun 是该平台唯一的开源方案。
- 分发形式：预编译的签名 `wintun.dll` 压缩内嵌进 `zjagent` 二进制，
  运行时释放到 Agent 安装目录（与 `zjagent.exe` 同目录）。
- 版本：0.14.1（`wintun.net/builds/wintun-0.14.1.zip`）
- 许可：**Wintun Prebuilt Binaries License**（WireGuard LLC）
- 许可文本原文：见 [`backend/cmd/zjagent/wintun/LICENSE.txt`](../backend/cmd/zjagent/wintun/LICENSE.txt)，
  安装后同样以 `wintun-LICENSE.txt` 释放到 Agent 安装目录。

要点（非法律意见，以原文为准）：

- §3(d) 允许在「随调用其 API 的其他软件一起分发」的前提下再分发；
  本项目仅通过 `wintun.h` 公开 API 调用（`WintunCreateAdapter` / `WintunStartSession` /
  `WintunReceivePacket` / `WintunSendPacket` 等），未修改 DLL 字节。
- 保留版权与许可声明（本文件 + 随 DLL 释放的许可文本）。
- 不使用 WireGuard / Wintun 名称宣传或背书本项目。
- 不单独转售或再许可该 DLL。

**本项目与 WireGuard LLC 无隶属关系，也未获其背书。**
