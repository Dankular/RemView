# Creates out\pkg with the signed driver package (test certificate). Does not need admin.
$ErrorActionPreference = 'Stop'
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$kit = 'C:\Program Files (x86)\Windows Kits\10'
$pkg = Join-Path $here 'out\pkg'
Remove-Item $pkg -Recurse -Force -ErrorAction SilentlyContinue
New-Item -ItemType Directory $pkg | Out-Null
Copy-Item "$here\out\remview_hid.dll" $pkg
# Unique DriverVer per build: Windows keeps the installed copy when the version is unchanged.
$now = Get-Date
$ver = "1.0.{0}.{1}" -f [int]($now - [datetime]'2026-01-01').TotalDays, [int]($now.TimeOfDay.TotalSeconds / 2)
(Get-Content "$here\remview-hid.inx" -Raw) -replace 'DriverVer=[^\r\n]*', ("DriverVer={0:MM/dd/yyyy},{1}" -f $now, $ver) | Set-Content "$pkg\remview_hid.inf" -Encoding Ascii
"driver version $ver"
$cert = Get-ChildItem Cert:\CurrentUser\My | Where-Object Subject -eq 'CN=RemView Test Driver' | Select-Object -First 1
if (-not $cert) {
    $cert = New-SelfSignedCertificate -Type CodeSigningCert -Subject 'CN=RemView Test Driver' -CertStoreLocation Cert:\CurrentUser\My -NotAfter (Get-Date).AddYears(5)
}
Export-Certificate -Cert $cert -FilePath "$here\out\remview-test.cer" | Out-Null
& "$kit\bin\10.0.26100.0\x86\Inf2Cat.exe" /driver:$pkg /os:10_x64 /uselocaltime | Select-Object -Last 4
if (-not (Test-Path "$pkg\remview_hid.cat")) { throw 'catalog not created' }
foreach ($f in 'remview_hid.dll', 'remview_hid.cat') {
    & "$kit\bin\10.0.26100.0\x64\signtool.exe" sign /fd SHA256 /sha1 $cert.Thumbprint "$pkg\$f" | Select-Object -Last 2
}
& "$kit\Tools\10.0.26100.0\x64\infverif.exe" /v "$pkg\remview_hid.inf" 2>&1 | Select-Object -Last 8
"package: $pkg"
