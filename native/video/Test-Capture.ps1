param(
    [Parameter(Mandatory = $true)] [string] $CaptureExe,
    [Parameter(Mandatory = $true)] [ValidatePattern('^\\\\\.\\DISPLAY[0-9]+$')] [string] $Monitor,
    [Parameter(Mandatory = $true)] [string] $OutputPath,
    [ValidateRange(1, 240)] [int] $Fps = 60,
    [ValidateRange(100, 60000)] [int] $BitrateKbps = 12000,
    [ValidateRange(1, 360000)] [int] $Frames = 1,
    [ValidateRange(1, 600000)] [int] $IdleTimeoutMs = 5000
)

$ErrorActionPreference = 'Stop'
$ffprobe = (Get-Command ffprobe -CommandType Application | Select-Object -First 1).Source
$ffmpeg = (Get-Command ffmpeg -CommandType Application | Select-Object -First 1).Source

$start = New-Object System.Diagnostics.ProcessStartInfo
$start.FileName = (Resolve-Path -LiteralPath $CaptureExe).Path
$start.Arguments = "--monitor $Monitor --fps $Fps --bitrate-kbps $BitrateKbps --frames $Frames --idle-timeout-ms $IdleTimeoutMs"
$start.UseShellExecute = $false
$start.RedirectStandardOutput = $true
$process = [System.Diagnostics.Process]::Start($start)

function Read-Exact([System.IO.Stream] $Stream, [byte[]] $Buffer, [int] $Count) {
    $offset = 0
    while ($offset -lt $Count) {
        $read = $Stream.Read($Buffer, $offset, $Count - $offset)
        if ($read -eq 0) {
            if ($offset -eq 0) { return $false }
            throw 'Incomplete access unit framing at end of stream.'
        }
        $offset += $read
    }
    return $true
}

$count = 0
$out = $null
try {
    $out = [System.IO.File]::Open($ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputPath),
                                 [System.IO.FileMode]::CreateNew, [System.IO.FileAccess]::Write)
    $prefix = New-Object byte[] 4
    $payload = New-Object byte[] 8585216
    $inputStream = $process.StandardOutput.BaseStream
    while (Read-Exact $inputStream $prefix $prefix.Length) {
        $size = [int64] $prefix[0] * 16777216 + [int64] $prefix[1] * 65536 + [int64] $prefix[2] * 256 + $prefix[3]
        if ($size -le 0 -or $size -gt $payload.Length) { throw "Invalid access unit length $size." }
        if (-not (Read-Exact $inputStream $payload $size)) { throw 'Capture ended before its advertised access unit.' }
        $out.Write($payload, 0, $size)
        $count++
    }
    $process.WaitForExit()
    if ($process.ExitCode -ne 0) { throw "Capture exited with status $($process.ExitCode) after $count access units." }
    if ($count -ne $Frames) { throw "Captured $count access units. Expected $Frames." }
} finally {
    if ($out) { $out.Dispose() }
    if (-not $process.HasExited) { $process.Kill(); $process.WaitForExit() }
    $process.Dispose()
}

$report = & $ffprobe -v error -select_streams v:0 -show_entries 'stream=codec_name,profile,pix_fmt,width,height,color_space,color_range,color_primaries,color_transfer' -of json $OutputPath
if ($LASTEXITCODE -ne 0) { throw 'ffprobe could not inspect the video stream.' }
$video = (($report -join "`n") | ConvertFrom-Json).streams[0]
if ($video.codec_name -ne 'hevc' -or $video.pix_fmt -ne 'yuv444p' -or $video.color_range -ne 'tv' -or
    $video.color_space -ne 'bt709' -or $video.color_transfer -ne 'bt709' -or $video.color_primaries -ne 'bt709') {
    throw "Unexpected stream format. $($video | ConvertTo-Json -Compress)"
}

$tracePath = "$OutputPath.trace.txt"
$trace = New-Object System.Diagnostics.ProcessStartInfo
$trace.FileName = $ffmpeg
$absoluteOutput = (Resolve-Path -LiteralPath $OutputPath).Path
$trace.Arguments = "-hide_banner -i `"$absoluteOutput`" -map 0:v:0 -c:v copy -bsf:v trace_headers -f null -"
$trace.UseShellExecute = $false
$trace.RedirectStandardError = $true
$traceProcess = [System.Diagnostics.Process]::Start($trace)
$traceFile = [System.IO.File]::Open($ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($tracePath),
                                   [System.IO.FileMode]::CreateNew, [System.IO.FileAccess]::Write)
try {
    $traceProcess.StandardError.BaseStream.CopyTo($traceFile)
    $traceProcess.WaitForExit()
    if ($traceProcess.ExitCode -ne 0) { throw 'FFmpeg trace_headers failed.' }
} finally {
    $traceFile.Dispose()
    $traceProcess.Dispose()
}
$chroma = Select-String -LiteralPath $tracePath -Pattern '\bchroma_format_idc\b.*\s=\s*([0-9]+)'
if (-not $chroma -or ($chroma | Where-Object { $_.Matches[0].Groups[1].Value -ne '3' })) {
    throw "The SPS chroma format is not 4:4:4. Inspect $tracePath."
}
$video | Add-Member -NotePropertyName UniqueAccessUnits -NotePropertyValue $count -PassThru
