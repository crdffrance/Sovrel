#ifndef SourceRoot
  #error Define SourceRoot with /DSourceRoot=...
#endif
#ifndef AppVersion
  #error Define AppVersion with /DAppVersion=...
#endif
#ifndef ReleaseTag
  #error Define ReleaseTag with /DReleaseTag=...
#endif

#define ProductName "CRDF Sovrel"

[Setup]
AppId=fr.crdf.sovrel
AppName={#ProductName}
AppVersion={#AppVersion}
AppVerName={#ProductName} {#AppVersion}
VersionInfoVersion={#AppVersion}
VersionInfoDescription={#ProductName} Setup
AppPublisher=CRDF
AppPublisherURL=https://www.crdf.fr/
AppSupportURL=https://github.com/crdffrance/Sovrel/issues
DefaultDirName={autopf}\Sovrel
DefaultGroupName={#ProductName}
DisableWelcomePage=no
DisableDirPage=yes
DisableProgramGroupPage=yes
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
PrivilegesRequired=admin
#if Ver >= EncodeVer(6,6,0)
WizardStyle=modern dynamic
#else
WizardStyle=modern
#endif
WizardImageFile={#SourceRoot}\packaging\assets\Sovrel-setup.bmp
#if Ver >= EncodeVer(6,5,2)
WizardSmallImageFile={#SourceRoot}\packaging\assets\Sovrel.png
#else
WizardSmallImageFile=
#endif
Compression=lzma2
SolidCompression=yes
OutputDir={#SourceRoot}\dist
OutputBaseFilename=sovrel-{#ReleaseTag}-setup-windows-amd64
SetupIconFile={#SourceRoot}\packaging\assets\Sovrel.ico
UninstallDisplayIcon={app}\Sovrel.ico
LicenseFile={#SourceRoot}\LICENSE
CloseApplications=yes
RestartApplications=no

[Messages]
SetupWindowTitle=Install %1
WelcomeLabel1=Set up {#ProductName}
WelcomeLabel2=Install [name/ver] to back up your folders to a local drive, a network share, or S3 storage.%n%nOpen {#ProductName} after setup to choose what to back up and when. If you already use {#ProductName}, your plans and recovery kit are preserved.
ReadyLabel1=Ready to install the {#ProductName} desktop app and command-line tools.
InstallingLabel=Installing {#ProductName} and preparing local setup.
FinishedHeadingLabel={#ProductName} is ready
FinishedLabel=Open {#ProductName} to create a backup plan or resume using an existing one.
FinishedLabelNoIcons=Open {#ProductName} to create a backup plan or resume using an existing one.

[Files]
Source: "{#SourceRoot}\packaging\preflight-windows.ps1"; DestName: "preflight.ps1"; Flags: dontcopy noencryption
Source: "{#SourceRoot}\stage\sovrel.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#SourceRoot}\stage\sovrel-gui.exe"; DestDir: "{app}"; DestName: "Sovrel-GUI.exe"; Flags: ignoreversion
Source: "{#SourceRoot}\packaging\assets\Sovrel.ico"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#SourceRoot}\packaging\install-windows.ps1"; DestDir: "{app}"; DestName: "install.ps1"; Flags: ignoreversion
Source: "{#SourceRoot}\packaging\uninstall-windows.ps1"; DestDir: "{app}"; DestName: "uninstall.ps1"; Flags: ignoreversion
Source: "{#SourceRoot}\LICENSE"; DestDir: "{app}"; Flags: ignoreversion

[Dirs]
; A keep-data uninstall leaves the application directory in place. Remove it
; after a later full uninstall when empty, without deleting user files.
Name: "{app}"; Flags: uninsalwaysuninstall

[Icons]
Name: "{commonprograms}\CRDF Sovrel"; Filename: "{app}\Sovrel-GUI.exe"; WorkingDir: "{app}"; IconFilename: "{app}\Sovrel.ico"; Comment: "CRDF Sovrel backups"

[Registry]
Root: HKLM; Subkey: "Software\Classes\*\shell\CRDFSovrel"; ValueType: string; ValueData: "Restore with CRDF Sovrel..."; Flags: uninsdeletekey
Root: HKLM; Subkey: "Software\Classes\*\shell\CRDFSovrel"; ValueType: string; ValueName: "Icon"; ValueData: "{app}\Sovrel.ico"
Root: HKLM; Subkey: "Software\Classes\*\shell\CRDFSovrel"; ValueType: string; ValueName: "MultiSelectModel"; ValueData: "Single"
Root: HKLM; Subkey: "Software\Classes\*\shell\CRDFSovrel\command"; ValueType: string; ValueData: """{app}\Sovrel-GUI.exe"" --restore-file ""%1"""

[InstallDelete]
Type: files; Name: "{commonprograms}\Sovrel.lnk"

[Run]
Filename: "{app}\Sovrel-GUI.exe"; Description: "Open {#ProductName}"; Flags: nowait postinstall skipifsilent runasoriginaluser

[Code]
var
  PostInstallFailed: Boolean;

function PowerShellPath(): String;
begin
  { Inno 6 runs as a 32-bit process even for an x64 installation. Launch the
    native PowerShell explicitly so Program Files, system modules and the
    scheduled-task path are checked in the same architecture as the payload. }
  Result := ExpandConstant('{sysnative}\WindowsPowerShell\v1.0\powershell.exe');
end;

function InitializeSetup(): Boolean;
var
  ExitCode: Integer;
begin
  Result := False;
  ExtractTemporaryFile('preflight.ps1');
  ExitCode := -1;
  if not ExecAndLogOutput(PowerShellPath(), '-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
    ExpandConstant('{tmp}\preflight.ps1') + '"', '', SW_HIDE, ewWaitUntilTerminated, ExitCode, nil) or
    (ExitCode <> 0) then
  begin
    Log('CRDF Sovrel preflight failed with exit code ' + IntToStr(ExitCode));
    SuppressibleMsgBox('CRDF Sovrel could not verify the installation path or existing backup profile. See the setup log for details before retrying.', mbError, MB_OK, IDOK);
    Exit;
  end;
  Result := True;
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
      '{#ProductName} could not finish installation');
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
    RunPowerShell(Arguments, '{#ProductName} could not finish uninstallation');
  end;
end;


[UninstallDelete]
Type: files; Name: "{app}\sovrel.exe.update-policy"
Type: files; Name: "{app}\sovrel.exe.update-status.json"
Type: files; Name: "{app}\sovrel.exe.update.log"
Type: files; Name: "{app}\sovrel.exe.update.lock"
Type: files; Name: "{app}\.sovrel-desktop-update-*.exe"
