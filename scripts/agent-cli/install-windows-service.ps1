param(
    [Parameter(Mandatory=$true)][string]$ConfigPath,
    [string]$ExecutablePath = (Join-Path $PSScriptRoot 'agent-cli.exe')
)
$ErrorActionPreference = 'Stop'
$agentExecutable = (Resolve-Path -LiteralPath $ExecutablePath).ProviderPath
$agentConfig = (Resolve-Path -LiteralPath $ConfigPath).ProviderPath
if (Get-Service -Name 'DistLogAgentCLI' -ErrorAction SilentlyContinue) {
    throw 'DistLogAgentCLI already exists. Stop/uninstall it explicitly before replacing the service.'
}
# Use the identity that owns the configured agent logins; do not silently run as SYSTEM.
$serviceCredential = Get-Credential -Message 'Windows account used to run registered agent executables'
$binaryPath = '"' + $agentExecutable + '" service run --config "' + $agentConfig + '"'
New-Service -Name 'DistLogAgentCLI' -DisplayName 'Distributed Log Agent CLI' -BinaryPathName $binaryPath -StartupType Automatic -Credential $serviceCredential
& sc.exe failure DistLogAgentCLI reset= 86400 actions= restart/5000/restart/15000/restart/60000
if ($LASTEXITCODE -ne 0) { throw 'Service created, but recovery policy setup failed. Inspect the service before starting.' }
Start-Service -Name 'DistLogAgentCLI'
Get-Service -Name 'DistLogAgentCLI'
