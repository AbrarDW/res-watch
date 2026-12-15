; Inno Setup script for the Windows installer, run by packaging\build-windows.ps1 with
;   /DAppVersion=0.2.0  /DArch=x64|arm64  /DSourceExe=path\to\reswatch.exe
;   /DLicense=path\to\LICENSE  /DNotices=path\to\THIRD_PARTY_NOTICES.txt
; Installs for the current user, so it needs no administrator rights.
#define AppName "res-watch"
#define AppUrl "https://github.com/AbrarDW/res-watch"
#define NumericVersion Copy(AppVersion, 1, Pos("-", AppVersion + "-") - 1)

[Setup]
; never change AppId: upgrades and uninstall find the installation by it
AppId={{6E0D7C57-3B0E-4F0C-9B0B-5B7E3D8A42C1}
AppName={#AppName}
AppVersion={#AppVersion}
AppVerName={#AppName} {#AppVersion}
AppPublisher={#AppName}
AppPublisherURL={#AppUrl}
VersionInfoVersion={#NumericVersion}
PrivilegesRequired=lowest
DefaultDirName={autopf}\res-watch
DisableProgramGroupPage=yes
DefaultGroupName={#AppName}
UninstallDisplayIcon={app}\reswatch.exe
OutputBaseFilename=reswatch_{#AppVersion}_windows_{#Arch}_setup
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
ChangesEnvironment=yes
; PrepareToInstall below stops a running copy itself
CloseApplications=no
#if Arch == "arm64"
ArchitecturesAllowed=arm64
ArchitecturesInstallIn64BitMode=arm64
#else
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
#endif

[Tasks]
Name: autostart; Description: "Start res-watch in the background when I sign in"
Name: addtopath; Description: "Add reswatch to my PATH (to run it from a terminal)"

[Files]
Source: "{#SourceExe}"; DestDir: "{app}"; DestName: "reswatch.exe"; Flags: ignoreversion
Source: "{#License}"; DestDir: "{app}"; DestName: "LICENSE.txt"; Flags: ignoreversion
Source: "{#Notices}"; DestDir: "{app}"; DestName: "THIRD_PARTY_NOTICES.txt"; Flags: ignoreversion

[Icons]
Name: "{group}\Start res-watch"; Filename: "{app}\reswatch.exe"; Comment: "Start the server (close its window to stop it)"
Name: "{group}\Open res-watch in the browser"; Filename: "http://localhost:8000"
Name: "{group}\res-watch setup"; Filename: "{cmd}"; Parameters: "/k """"{app}\reswatch.exe"" setup"""; IconFilename: "{app}\reswatch.exe"
Name: "{group}\Uninstall res-watch"; Filename: "{uninstallexe}"

[Registry]
; conhost --headless runs the console program without opening a window
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "res-watch"; \
  ValueData: """{sys}\conhost.exe"" --headless ""{app}\reswatch.exe"""; Tasks: autostart; Flags: uninsdeletevalue

[Run]
Filename: "{sys}\conhost.exe"; Parameters: "--headless ""{app}\reswatch.exe"""; Description: "Start res-watch now"; \
  Flags: postinstall nowait skipifsilent
Filename: "http://localhost:8000"; Description: "Open res-watch in the browser"; Flags: postinstall shellexec nowait skipifsilent

[Code]
const
  EnvKey = 'Environment';
  RunKey = 'Software\Microsoft\Windows\CurrentVersion\Run';

{ Stops only the copy in this install folder; a reswatch.exe running from elsewhere is left alone. }
procedure StopInstalledCopy();
var
  Exe, Cmd: String;
  Code: Integer;
begin
  Exe := ExpandConstant('{app}\reswatch.exe');
  StringChangeEx(Exe, '''', '''''', True);
  Cmd := '-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "Get-Process reswatch -ErrorAction SilentlyContinue | ' +
    'Where-Object { $_.Path -eq ''' + Exe + ''' } | ForEach-Object { $_.Kill(); [void]$_.WaitForExit(5000) }"';
  Exec(ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'), Cmd, '', SW_HIDE, ewWaitUntilTerminated, Code);
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  StopInstalledCopy();
  Result := '';
end;

{ Returns PATH without this install folder. }
function PathWithoutApp(Path: String): String;
var
  App, Item: String;
  P: Integer;
begin
  App := Lowercase(RemoveBackslashUnlessRoot(ExpandConstant('{app}')));
  Result := '';
  while Path <> '' do
  begin
    P := Pos(';', Path);
    if P = 0 then P := Length(Path) + 1;
    Item := Copy(Path, 1, P - 1);
    Delete(Path, 1, P);
    if (Item <> '') and (Lowercase(RemoveBackslashUnlessRoot(Item)) <> App) then
    begin
      if Result <> '' then Result := Result + ';';
      Result := Result + Item;
    end;
  end;
end;

procedure UpdatePath(Add: Boolean);
var
  Old, New: String;
begin
  if not RegQueryStringValue(HKCU, EnvKey, 'Path', Old) then Old := '';
  New := PathWithoutApp(Old);
  if Add then
  begin
    if New <> '' then New := New + ';';
    New := New + ExpandConstant('{app}');
  end
  else if Pos(Lowercase(ExpandConstant('{app}')), Lowercase(Old)) = 0 then
    Exit;  { nothing of ours in PATH: leave the value exactly as it was }
  RegWriteExpandStringValue(HKCU, EnvKey, 'Path', New);
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
  begin
    UpdatePath(WizardIsTaskSelected('addtopath'));
    if not WizardIsTaskSelected('autostart') then  { unticked on an upgrade }
      RegDeleteValue(HKCU, RunKey, 'res-watch');
  end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usUninstall then
  begin
    StopInstalledCopy();
    UpdatePath(False);
  end;
end;
