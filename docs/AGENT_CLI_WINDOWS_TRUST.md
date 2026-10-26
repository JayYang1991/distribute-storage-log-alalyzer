# Windows 客户端被应用控制拦截的定位与签名

## 识别实际拦截来源

若程序在启动前报告“应用程序控制策略已阻止此文件”，先检查 **事件查看器 → 应用程序和服务日志 → Microsoft → Windows → CodeIntegrity → Operational**。事件 3077 的文件路径、时间和 Policy ID 用于区分操作系统拒绝加载与客户端自己的启动错误。

PowerShell 只读检查：

```powershell
Get-AuthenticodeSignature -LiteralPath .\agent-cli.exe
Get-FileHash -LiteralPath .\agent-cli.exe -Algorithm SHA256
Get-Item -LiteralPath .\agent-cli.exe -Stream *
Get-WinEvent -FilterHashtable @{
  LogName = 'Microsoft-Windows-CodeIntegrity/Operational'
  Id = 3077
} -MaxEvents 5 | Format-List TimeCreated, Message
```

“以前可以运行”不代表新构建会被自动信任。同一份源码仅改变版本信息、构建元数据或编译参数，也会改变二进制哈希。Smart App Control 会结合可信签名及信誉判断，未知的未签名构建可能被拒绝。事件本身不等于认定项目含恶意代码。

若文件没有 `Zone.Identifier`，解除下载标记不能解决签名信任问题。改目录、重命名和 Defender 扫描排除也不是代码完整性签名修复方式。不要关闭 SAC、删除策略文件、安装自制受信根或修改代码完整性注册表来绕过拦截。

## 发布端签名

面向启用 Smart App Control 的用户，发布者应使用受信任签发方提供的代码签名证书或 Artifact Signing 服务。自签名证书不等同于 SAC 接受的公开信任签名。签名需要发布者已经持有的证书和私钥；仓库不会生成或安装证书。

先按正常方式构建安装包，再在持有签名身份的 Windows 签名主机执行。若该主机的 PowerShell 策略要求脚本签名，应先使用组织认可的证书对签名脚本本身签名；不要修改执行策略来绕过要求。WSL UNC 路径也可能按远程脚本校验。

执行示例：

```powershell
.\tools\sign_agent_cli_windows.ps1 `
  -PackageRoot .\dist\agent-cli `
  -CertificateThumbprint '<已有 CA 代码签名证书的 40 位指纹>'
```

脚本会签名存在的 Windows amd64/arm64 客户端、校验 Authenticode 状态、重新生成 ZIP，并更新 `SHA256SUMS` 和 `agent-cli-SHA256SUMS.txt`。保留其他平台的校验项。签名后不能再次运行构建脚本覆盖签名文件；发布前应在目标 Windows 策略下实际启动并检查证书链、时间戳与版本。

没有证书时脚本会在修改包文件前失败。它不保证组织自定义策略允许该证书；企业 App Control 的允许范围仍由管理员按组织策略管理。

## 与 OpenCode 模型问题区分

`agent-cli check` 通过仅说明配置合法。客户端显示“在线、可执行”也不代表模型提供商有可用额度。

- `Free usage limit reached`：提供商额度耗尽，需要账户恢复额度或配置已有可用模型；换同一提供商的免费模型不保证恢复。
- `Database is not empty and has no session table`：OpenCode 本地数据库异常，应先备份并按 OpenCode 版本的恢复流程处理。验收可使用独立的 `XDG_DATA_HOME`，避免覆盖原有会话，但独立目录不会自动继承登录凭据。
- 模型未完成前的超时、审核拒绝与客户端加载被操作系统阻止是不同问题，应分别记录。

不要把 API Key、运行环境 Token 或 OpenCode 登录凭据写进截图、验收文档或 Git。

参考：[微软 SAC 常见问题](https://support.microsoft.com/en-us/windows/security/threat-malware-protection/smart-app-control-frequently-asked-questions)、[符合 SAC 要求的代码签名](https://learn.microsoft.com/windows/apps/develop/smart-app-control/code-signing-for-smart-app-control)。
