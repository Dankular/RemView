# Removes the device, the driver package and the certificate trust. Run elevated.
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$devcon = 'C:\Program Files (x86)\Windows Kits\10\Tools\10.0.26100.0\x64\devcon.exe'
& $devcon remove 'Root\RemViewHid'
pnputil /enum-drivers | Select-String -Context 1,0 'remview_hid.inf' | ForEach-Object { if ($_.Context.PreContext[0] -match '(oem\d+\.inf)') { pnputil /delete-driver $Matches[1] /uninstall /force } }
foreach ($s in 'Root', 'TrustedPublisher') { Get-ChildItem "Cert:\LocalMachine\$s" | Where-Object Subject -eq 'CN=RemView Test Driver' | Remove-Item }
