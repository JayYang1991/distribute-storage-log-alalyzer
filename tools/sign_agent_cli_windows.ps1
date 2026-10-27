# Sign packaged Windows clients with an existing trusted code-signing identity.
# No certificates are created or installed and no OS trust policies are changed.
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$PackageRoot,
    [Parameter(Mandatory = $true)][string]$CertificateThumbprint,
    [string]$TimestampServer = 'http://timestamp.digicert.com'
)
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path -LiteralPath $PackageRoot).Path
$thumbprint = $CertificateThumbprint.Replace(' ', '')
if ($thumbprint -notmatch '^[0-9A-Fa-f]{40}$') {
    throw 'Supply the thumbprint of an existing CA-issued code-signing certificate.'
}
$certificate = @(
    Get-ChildItem Cert:\CurrentUser\My -CodeSigningCert
    Get-ChildItem Cert:\LocalMachine\My -CodeSigningCert
) | Where-Object { $_.Thumbprint -eq $thumbprint -and $_.HasPrivateKey } | Select-Object -First 1
if (-not $certificate) {
    throw 'No matching code-signing certificate with a private key is available. No package files were changed.'
}
if ($certificate.NotAfter -le (Get-Date) -or $certificate.NotBefore -gt (Get-Date)) {
    throw 'The signing certificate is outside its validity period.'
}
$targets = @('windows-amd64', 'windows-arm64') | Where-Object {
    Test-Path -LiteralPath (Join-Path $root "$_/agent-cli.exe")
}
if (-not $targets) { throw 'No packaged Windows agent-cli.exe files found.' }
Add-Type -AssemblyName System.IO.Compression
$checksums = @{}
$checksumFile = Join-Path $root 'SHA256SUMS'
if (Test-Path -LiteralPath $checksumFile) {
    foreach ($line in Get-Content -LiteralPath $checksumFile) {
        if ($line -match '^([a-fA-F0-9]{64})  (agent-cli-[a-z0-9-]+\.(zip|tar\.gz))$') {
            $checksums[$Matches[2]] = $Matches[1].ToLowerInvariant()
        }
    }
}
foreach ($target in $targets) {
    $directory = Join-Path $root $target
    $binary = Join-Path $directory 'agent-cli.exe'
    $signature = Set-AuthenticodeSignature -LiteralPath $binary -Certificate $certificate -HashAlgorithm SHA256 -TimestampServer $TimestampServer
    if ($signature.Status -ne 'Valid' -or (Get-AuthenticodeSignature -LiteralPath $binary).Status -ne 'Valid') {
        throw "Signature verification failed for $target. Do not publish this package."
    }
    $name = "agent-cli-$target.zip"
    $archivePath = Join-Path $root $name
    $temporary = Join-Path $root ('.signed-' + [guid]::NewGuid().ToString('N') + '.zip')
    $stream = [System.IO.File]::Open($temporary, [System.IO.FileMode]::CreateNew)
    try {
        $zip = [System.IO.Compression.ZipArchive]::new($stream, [System.IO.Compression.ZipArchiveMode]::Create, $true)
        try {
            foreach ($file in Get-ChildItem -LiteralPath $directory -File | Sort-Object Name) {
                $entry = $zip.CreateEntry("agent-cli-$target/$($file.Name)", [System.IO.Compression.CompressionLevel]::Optimal)
                $output = $entry.Open()
                $inputFile = $file.OpenRead()
                try { $inputFile.CopyTo($output) } finally { $inputFile.Dispose(); $output.Dispose() }
            }
        } finally { $zip.Dispose() }
    } finally { $stream.Dispose() }
    Move-Item -LiteralPath $temporary -Destination $archivePath -Force
    $checksums[$name] = (Get-FileHash -LiteralPath $archivePath -Algorithm SHA256).Hash.ToLowerInvariant()
    Write-Output "[$(Get-Date -Format o)] Signed, verified and repackaged: $name"
}
$lines = @($checksums.Keys | Sort-Object | ForEach-Object { "$($checksums[$_])  $_" })
$content = ($lines -join "`n") + "`n"
[System.IO.File]::WriteAllText($checksumFile, $content, [System.Text.UTF8Encoding]::new($false))
[System.IO.File]::WriteAllText((Join-Path $root 'agent-cli-SHA256SUMS.txt'), $content, [System.Text.UTF8Encoding]::new($false))
