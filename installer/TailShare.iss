#if Ver < EncodeVer(6,7,0)
#error Inno Setup 6.7+ required
#endif
#ifndef Version
#error Supply /DVersion=X.Y.Z
#endif
#ifndef Stage
#error Supply /DStage=absolute-path-to-extracted-Windows-zip
#endif

[Setup]
#ifdef SmokeTest
AppId=TailShare-Isolated-Installer-Test
DefaultDirName={localappdata}\TailShare-Installer-Test
Uninstallable=yes
CreateUninstallRegKey=no
#else
AppId={{CAF61709-BE8E-4F60-878F-FA96CB27D251}
DefaultDirName={localappdata}\Programs\TailShare
#endif
AppName=TailShare
AppVersion={#Version}
AppPublisher=bropines
AppPublisherURL=https://github.com/bropines/tailshare
VersionInfoVersion={#Version}
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
MinVersion=10.0
PrivilegesRequired=lowest
DisableProgramGroupPage=yes
DisableDirPage=no
DisableWelcomePage=no
WizardStyle=modern dynamic windows11 hidebevels
WizardBackColor=#F6F9FE
WizardBackColorDynamicDark=#18212F
WizardSmallImageFile=TailShare.png
WizardImageFile=TailShare.png
SetupIconFile=TailShare.ico
UninstallDisplayIcon={app}\TailShare.ico
Compression=lzma2
SolidCompression=yes
CloseApplications=no
RestartApplications=no
OutputBaseFilename=TailShare-Setup-x64

[Languages]
Name: "en"; MessagesFile: "compiler:Default.isl"
Name: "ru"; MessagesFile: "compiler:Languages\Russian.isl"

[CustomMessages]
en.CloseApp=Finish transfers and exit TailShare from the notification area first.
ru.CloseApp=Завершите передачи и выберите «Выход» в меню TailShare в трее.
en.Occupied=Choose a different folder. A portable copy or another program is already here.
ru.Occupied=Здесь уже есть переносная копия или другая программа. Выберите другую папку.
en.Explorer=Add TailShare to File Explorer and Send to
ru.Explorer=Добавить TailShare в Проводник и меню «Отправить»

[Files]
Source: "TailShare.install.ini"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\tailshare.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\tailshare-ui.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "TailShare.ico"; DestDir: "{app}"; Flags: ignoreversion

#ifndef SmokeTest
[Tasks]
Name: explorer; Description: "{cm:Explorer}"; Flags: unchecked
Name: desktopicon; Description: "{cm:CreateDesktopIcon}"; Flags: unchecked

[Icons]
Name: "{userprograms}\TailShare"; Filename: "{app}\tailshare.exe"; IconFilename: "{app}\TailShare.ico"
Name: "{userdesktop}\TailShare"; Filename: "{app}\tailshare.exe"; IconFilename: "{app}\TailShare.ico"; Tasks: desktopicon

[Run]
Filename: "{app}\tailshare.exe"; Parameters: "shell install"; Flags: runhidden waituntilterminated; Tasks: explorer
Filename: "{app}\tailshare.exe"; Description: "{cm:LaunchProgram,TailShare}"; Flags: postinstall nowait skipifsilent unchecked
[UninstallRun]
Filename: "{app}\tailshare.exe"; Parameters: "shell remove"; Flags: runhidden waituntilterminated skipifdoesntexist; RunOnceId: "Explorer"; Tasks: explorer
#endif

[Code]
function LockFile(Name: String; Access, Share, Security, Disposition, Flags, Template: LongWord): THandle;
  external 'CreateFileW@kernel32.dll stdcall';
function ReleaseFile(H: THandle): Boolean;
  external 'CloseHandle@kernel32.dll stdcall';

function Busy(Path: String): Boolean;
var F: THandle;
begin
  Result := False;
  if not FileExists(Path) then exit;
  F := LockFile(Path, $40000000, 0, 0, 3, 0, 0);
  Result := F = THandle(-1);
  if not Result then ReleaseFile(F);
end;

function Running: Boolean;
begin
  Result := Busy(ExpandConstant('{app}\tailshare.exe')) or Busy(ExpandConstant('{app}\tailshare-ui.exe'));
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  Result := '';
  if (FileExists(ExpandConstant('{app}\tailshare.exe')) or FileExists(ExpandConstant('{app}\tailshare-ui.exe'))
     or FileExists(ExpandConstant('{app}\TailShare.install.ini')) or FileExists(ExpandConstant('{app}\TailShare.ico')))
     and (GetIniString('Install', 'ID', '', ExpandConstant('{app}\TailShare.install.ini')) <>
          'CAF61709-BE8E-4F60-878F-FA96CB27D251') then
    Result := CustomMessage('Occupied')
  else if Running then Result := CustomMessage('CloseApp');
end;

function InitializeUninstall: Boolean;
begin
  Result := not Running;
  if not Result then SuppressibleMsgBox(CustomMessage('CloseApp'), mbError, MB_OK, IDOK);
end;
