#if Ver < EncodeVer(6,7,0)
#error Inno Setup 6.7+ required
#endif
#ifndef Version
#error Supply /DVersion=X.Y.Z
#endif
#ifndef NumericVersion
#define NumericVersion Version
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
DefaultDirName={code:InstallFolder}
#endif
AppName=TailShare
AppVersion={#Version}
AppPublisher=bropines
AppPublisherURL=https://github.com/bropines/tailshare
VersionInfoVersion={#NumericVersion}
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
Source: "{#Stage}\TailShare-Legal.zip"; DestDir: "{app}"; Flags: ignoreversion
Source: "TailShare.install.ini"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\tailshare.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\tailshare-ui.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "TailShare.ico"; DestDir: "{app}"; Flags: ignoreversion

#ifndef SmokeTest
[Tasks]
Name: explorer; Description: "{cm:Explorer}"; Flags: unchecked
Name: desktopicon; Description: "{cm:CreateDesktopIcon}"; Flags: unchecked

[Registry]
Root: HKCU; Subkey: "Software\Classes\AppUserModelId\Bropines.TailShare"; ValueType: string; ValueName: "DisplayName"; ValueData: "TailShare"; Flags: uninsdeletevalue uninsdeletekeyifempty
Root: HKCU; Subkey: "Software\Classes\AppUserModelId\Bropines.TailShare"; ValueType: string; ValueName: "IconUri"; ValueData: "{app}\TailShare.ico"; Flags: uninsdeletevalue uninsdeletekeyifempty

[Icons]
Name: "{userprograms}\TailShare"; Filename: "{app}\tailshare.exe"; IconFilename: "{app}\tailshare.exe"; Parameters: "{code:StartArguments}"; AppUserModelID: "Bropines.TailShare"
Name: "{userdesktop}\TailShare"; Filename: "{app}\tailshare.exe"; IconFilename: "{app}\TailShare.ico"; Tasks: desktopicon

[Run]
Filename: "{app}\tailshare.exe"; Parameters: "shell install"; Flags: runhidden waituntilterminated; Tasks: explorer
Filename: "{app}\tailshare.exe"; Description: "{cm:LaunchProgram,TailShare}"; Flags: postinstall nowait skipifsilent unchecked
[UninstallRun]
Filename: "{app}\tailshare.exe"; Parameters: "shell remove"; Flags: runhidden waituntilterminated skipifdoesntexist; RunOnceId: "Explorer"; Tasks: explorer
#endif

[Code]
#ifndef SmokeTest
function StartArguments(Param: String): String;
var
  Path: String;
  Shell, Link: Variant;
begin
  Result := '';
  Path := ExpandConstant('{userprograms}\TailShare.lnk');
  if not FileExists(Path) then exit;
  try
    Shell := CreateOleObject('WScript.Shell');
    Link := Shell.CreateShortcut(Path);
    if (CompareText(Link.TargetPath, ExpandConstant('{app}\tailshare.exe')) = 0)
       and (Link.Arguments = '--tray') then Result := '--tray';
  except
    Log('Could not read the previous shortcut. Using normal startup.');
  end;
end;
#endif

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

function LegacyPair(Dir: String): Boolean;
begin
  // Only the unmarked public v0.3.1 ZIP shared the installed profile.
  Result := False;
  if not FileExists(Dir + '\tailshare.exe') or not FileExists(Dir + '\tailshare-ui.exe')
    or FileExists(Dir + '\TailShare.ico') or FileExists(Dir + '\TailShare.install.ini') then exit;
  try
    Result := (CompareText(GetSHA256OfFile(Dir + '\tailshare.exe'), '256cb5feffda0ee1bb3f0983e3912d6b04eecb16ce33d9c6a7b998f872e71fd9') = 0)
      and (CompareText(GetSHA256OfFile(Dir + '\tailshare-ui.exe'), '5ca82efce85a3e1490f3ec4406daf90eed172ead91e5bb14697aafea5d586519') = 0);
  except
    Result := False;
  end;
end;

function Occupied(Dir: String): Boolean;
begin
  Result := True;
  if FileExists(Dir + '\TailShare.portable') or DirExists(Dir + '\TailShare.portable') then exit;
  Result := (FileExists(Dir + '\tailshare.exe') or FileExists(Dir + '\tailshare-ui.exe')
     or FileExists(Dir + '\TailShare.install.ini') or FileExists(Dir + '\TailShare.ico'))
     and (GetIniString('Install', 'ID', '', Dir + '\TailShare.install.ini') <>
          'CAF61709-BE8E-4F60-878F-FA96CB27D251') and not LegacyPair(Dir);
end;

function InstallFolder(Param: String): String;
begin
  Result := ExpandConstant('{localappdata}\Programs\TailShare');
  if Occupied(Result) then Result := Result + ' Desktop';
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  Result := '';
  if Occupied(ExpandConstant('{app}')) then begin
    Log('TailShare-Occupied');
    Result := CustomMessage('Occupied');
  end else if Running then begin
    Log('TailShare-Busy');
    Result := CustomMessage('CloseApp');
  end;
end;

#ifndef SmokeTest
procedure CurUninstallStepChanged(Step: TUninstallStep);
var Cmd, Key: String;
begin
  Key := 'Software\Microsoft\Windows\CurrentVersion\Run';
  if (Step = usUninstall) and RegQueryStringValue(HKCU, Key, 'TailShare', Cmd)
     and (Cmd = ExpandConstant('"{app}\tailshare.exe" --tray')) then
    RegDeleteValue(HKCU, Key, 'TailShare');
end;
#endif

function InitializeUninstall: Boolean;
begin
  Result := not Running;
  if not Result then SuppressibleMsgBox(CustomMessage('CloseApp'), mbError, MB_OK, IDOK);
end;
