$ErrorActionPreference = 'Stop'
Add-Type @'
using System;
using System.Runtime.InteropServices;
public static class SovrelTestInput {
    [StructLayout(LayoutKind.Sequential)] public struct RECT { public int Left,Top,Right,Bottom; }
    [StructLayout(LayoutKind.Sequential)] public struct POINT { public int X,Y; }
    [DllImport("user32.dll")] public static extern bool GetClientRect(IntPtr window, out RECT rect);
    [DllImport("user32.dll")] public static extern bool ClientToScreen(IntPtr window, ref POINT point);
    [DllImport("user32.dll", SetLastError=true)] public static extern bool PostMessage(IntPtr window, uint message, IntPtr wparam, IntPtr lparam);
}
'@
function Get-SovrelWindow {
    $expected = Join-Path $env:ProgramFiles 'Sovrel\Sovrel-GUI.exe'
    $window = @(Get-Process Sovrel-GUI -ErrorAction SilentlyContinue | Where-Object {
        $_.Path -eq $expected -and $_.SessionId -eq (Get-Process -Id $PID).SessionId -and $_.MainWindowHandle -ne 0
    })
    if ($window.Count -ne 1) { throw "Expected one visible Sovrel test window, found $($window.Count)" }
    $window[0].MainWindowHandle
}
function Send-SovrelMessage([uint32]$message,[long]$wparam,[long]$lparam) {
    if (![SovrelTestInput]::PostMessage($script:window,$message,[IntPtr]$wparam,[IntPtr]$lparam)) {
        throw "Sovrel did not accept message $message"
    }
}
function Click-Sovrel([int]$x,[int]$y) {
    if ($x -lt 0 -or $x -ge $script:size.Right -or $y -lt 0 -or $y -ge $script:size.Bottom) { throw "Point outside Sovrel: $x,$y" }
    $point = ($y -shl 16) -bor $x
    Send-SovrelMessage 0x0200 0 $point
    Send-SovrelMessage 0x0201 1 $point
    Send-SovrelMessage 0x0202 0 $point
    Start-Sleep -Milliseconds 225
}
function Type-Sovrel([string]$text) {
    foreach ($letter in $text.ToCharArray()) { Send-SovrelMessage 0x0102 ([int]$letter) 1 }
    Start-Sleep -Milliseconds 225
}
function Scroll-Sovrel([int]$x,[int]$y,[int]$steps) {
    if ($x -lt 0 -or $x -ge $script:size.Right -or $y -lt 0 -or $y -ge $script:size.Bottom) { throw "Point outside Sovrel: $x,$y" }
    $screen = New-Object SovrelTestInput+POINT
    $screen.X, $screen.Y = $x, $y
    if (![SovrelTestInput]::ClientToScreen($script:window,[ref]$screen)) { throw 'Cannot locate the Sovrel client point' }
    Send-SovrelMessage 0x0200 0 (($y -shl 16) -bor $x)
    for ($i=0; $i -lt [Math]::Abs($steps); $i++) {
        Send-SovrelMessage 0x020A ((120 * [Math]::Sign($steps)) -shl 16) (($screen.Y -shl 16) -bor ($screen.X -band 0xffff))
    }
    Start-Sleep -Milliseconds 225
}
$script:window = Get-SovrelWindow
$script:size = New-Object SovrelTestInput+RECT
if (![SovrelTestInput]::GetClientRect($script:window,[ref]$script:size)) { throw 'Cannot get Sovrel client rectangle' }
