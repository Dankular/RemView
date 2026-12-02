# Installs the test-signed RemView HID driver. Run elevated. Trusts out\remview-test.cer
# for this machine (Root + TrustedPublisher); uninstall.ps1 removes both the device and the trust.
$ErrorActionPreference = 'Stop'
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$log = Join-Path $here 'out\install.log'
Start-Transcript $log -Force | Out-Null
try {
    $cer = Join-Path $here 'out\remview-test.cer'
    foreach ($s in 'Root', 'TrustedPublisher') { Import-Certificate -FilePath $cer -CertStoreLocation "Cert:\LocalMachine\$s" | Out-Null }
    $devcon = 'C:\Program Files (x86)\Windows Kits\10\Tools\10.0.26100.0\x64\devcon.exe'
    & $devcon install "$here\out\pkg\remview_hid.inf" 'Root\RemViewHid'
    "devcon exit: $LASTEXITCODE"
    pnputil /enum-devices /class HIDClass /connected | Select-String -Context 0,4 'RemView'
} finally { Stop-Transcript | Out-Null }
