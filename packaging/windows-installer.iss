#ifndef SourceRoot
  #error Define SourceRoot with /DSourceRoot=...
#endif
#ifndef AppVersion
  #error Define AppVersion with /DAppVersion=...
#endif
#ifndef ReleaseTag
  #error Define ReleaseTag with /DReleaseTag=...
#endif

[Setup]
AppId=fr.crdf.sovrel
AppName=Sovrel
AppVersion={#AppVersion}
AppPublisher=CRDF
AppPublisherURL=https://www.crdf.fr/
AppSupportURL=https://github.com/crdffrance/Sovrel/issues
DefaultDirName={autopf}\Sovrel
DefaultGroupName=Sovrel
DisableDirPage=yes
DisableProgramGroupPage=yes
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
PrivilegesRequired=admin
WizardStyle=modern
Compression=lzma2
SolidCompression=yes
OutputDir={#SourceRoot}\dist
OutputBaseFilename=sovrel-{#ReleaseTag}-setup-windows-amd64
SetupIconFile={#SourceRoot}\packaging\assets\Sovrel.ico
UninstallDisplayIcon={app}\Sovrel.ico
LicenseFile={#SourceRoot}\LICENSE
CloseApplications=yes
RestartApplications=no

[Files]
Source: "{#SourceRoot}\stage\sovrel.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#SourceRoot}\stage\sovrel-gui.exe"; DestDir: "{app}"; DestName: "Sovrel-GUI.exe"; Flags: ignoreversion
Source: "{#SourceRoot}\packaging\assets\Sovrel.ico"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#SourceRoot}\packaging\install-windows.ps1"; DestDir: "{app}"; DestName: "install.ps1"; Flags: ignoreversion
Source: "{#SourceRoot}\packaging\uninstall-windows.ps1"; DestDir: "{app}"; DestName: "uninstall.ps1"; Flags: ignoreversion
Source: "{#SourceRoot}\LICENSE"; DestDir: "{app}"; Flags: ignoreversion

[Run]
Filename: "{app}\Sovrel-GUI.exe"; Description: "Open Sovrel"; Flags: nowait postinstall skipifsilent runasoriginaluser

[Code]
var
  PostInstallFailed: Boolean;

function PowerShellPath(): String;
begin
  Result := ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe');
end;

procedure RunPowerShell(const Arguments, ErrorText: String);
var
  ExitCode: Integer;
begin
  ExitCode := -1;
  if not ExecAndLogOutput(PowerShellPath(), Arguments, '', SW_HIDE, ewWaitUntilTerminated, ExitCode, nil) or
     (ExitCode <> 0) then
    RaiseException(ErrorText + ' (exit code ' + IntToStr(ExitCode) + ').');
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
  begin
    PostInstallFailed := True;
    RunPowerShell('-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
      ExpandConstant('{app}\install.ps1') + '" -NoSetup -AlreadyStaged',
      'Sovrel could not finish installation');
    PostInstallFailed := False;
  end;
end;

function GetCustomSetupExitCode(): Integer;
begin
  if PostInstallFailed then
    Result := 1
  else
    Result := 0;
end;

function KeepDataRequested(): Boolean;
begin
  Result := Pos(' /KEEPDATA ', ' ' + UpperCase(GetCmdTail()) + ' ') > 0;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Arguments: String;
begin
  if CurUninstallStep = usUninstall then
  begin
    Arguments := '-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
      ExpandConstant('{app}\uninstall.ps1') + '" -ExternalInstaller';
    if KeepDataRequested() then
      Arguments := Arguments + ' -KeepData';
    RunPowerShell(Arguments, 'Sovrel could not finish uninstallation');
  end;
end;
