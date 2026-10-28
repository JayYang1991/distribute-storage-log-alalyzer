$ErrorActionPreference = 'SilentlyContinue'
$serviceName = 'DistLogAgentCLI'

$svc = Get-Service -Name $serviceName -ErrorAction SilentlyContinue
if ($null -eq $svc) {
    Write-Host "[Agent-CLI] Windows service $serviceName does not exist."
    exit 0
}

Write-Host "[Agent-CLI] Stopping service $serviceName..."
Stop-Service -Name $serviceName -Force -ErrorAction SilentlyContinue

Write-Host "[Agent-CLI] Removing service $serviceName..."
& sc.exe delete $serviceName
if ($LASTEXITCODE -eq 0) {
    Write-Host "[Agent-CLI] [OK] Windows service $serviceName successfully uninstalled."
} else {
    Write-Warning "[Agent-CLI] sc.exe delete exited with status: $LASTEXITCODE"
}
