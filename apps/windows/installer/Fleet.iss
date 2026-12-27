; SPDX-License-Identifier: AGPL-3.0-or-later
; Copyright (C) 2026 Cenvero / Shubhdeep Singh
;
; The installer of the Windows app. scripts/installer.ps1 builds it and gives it
; Version, Numbers (the same as X.Y.Z.0), Architecture, Folder (the app) and Output.
;
; The app updates itself by letting its whole folder change places with a new
; one, so that folder holds nothing but the app:
;
;   %LOCALAPPDATA%\Programs\FleetApp\app        the app; app.next and app.old beside it while it updates
;   %LOCALAPPDATA%\Programs\FleetApp\uninstall  the uninstaller
;
; Not Programs\Fleet: fleet itself may be there, in Programs\fleet.

[Setup]
; internal/appswap/installed_windows.go looks for the entry under installed apps by this name.
AppId={{242A1CF2-1AE2-4E7F-B56A-18FFFD8FF3A3}
AppName=Fleet
AppVersion={#Version}
AppPublisher=Fleet
AppPublisherURL=https://fleet.cenvero.org
AppSupportURL=https://github.com/cenvero/cenvero-fleet/issues
AppUpdatesURL=https://github.com/cenvero/cenvero-fleet/releases
VersionInfoVersion={#Numbers}
VersionInfoTextVersion={#Version}
VersionInfoProductTextVersion={#Version}
VersionInfoDescription=Fleet Setup
PrivilegesRequired=lowest
MinVersion=10.0.19041
#if Architecture == "arm64"
ArchitecturesAllowed=arm64
ArchitecturesInstallIn64BitMode=arm64
#else
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
#endif
DefaultDirName={localappdata}\Programs\FleetApp
UninstallFilesDir={app}\uninstall
UninstallDisplayName=Fleet
UninstallDisplayIcon={app}\app\FleetApp.exe
DisableWelcomePage=yes
DisableDirPage=yes
DisableProgramGroupPage=yes
; The code below does it: Windows would only ask, and the app stays in the notification area.
CloseApplications=no
WizardStyle=modern dynamic
WizardSizePercent=100
WizardImageFile=
WizardSmallImageFile=..\Fleet.App\Assets\Fleet.png
SetupIconFile=..\Fleet.App\Assets\Fleet.ico
#ifdef Fast
Compression=lzma2/fast
#else
Compression=lzma2/max
#endif
SolidCompression=yes
OutputDir={#Output}
OutputBaseFilename=Fleet-{#Version}-setup-{#Architecture}
#ifdef Signed
SignTool=fleet
SignedUninstaller=yes
#endif

[Files]
Source: "{#Folder}\*"; DestDir: "{app}\app"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{userprograms}\Fleet"; Filename: "{app}\app\FleetApp.exe"

[Run]
Filename: "{app}\app\FleetApp.exe"; Description: "Open Fleet"; Flags: nowait postinstall skipifsilent
Filename: "https://developer.microsoft.com/microsoft-edge/webview2/consumer/"; Description: "Get WebView2 from Microsoft (Fleet's terminal needs it, and this PC does not have it)"; Flags: shellexec nowait postinstall skipifsilent; Check: LacksWebView
; Without a window that asks, an app that was open is open again afterwards.
Filename: "{app}\app\FleetApp.exe"; Flags: nowait; Check: ShouldReopen

[UninstallDelete]
Type: filesandordirs; Name: "{app}\app"
Type: filesandordirs; Name: "{app}\app.next"
Type: filesandordirs; Name: "{app}\app.old"
Type: filesandordirs; Name: "{app}\app.before"
Type: filesandordirs; Name: "{app}\.fleet-update-*"
Type: dirifempty; Name: "{app}"

[Messages]
SetupWindowTitle=Fleet
WizardReady=Install Fleet
ReadyLabel1=Fleet shows your servers and lets you look after them.
ReadyLabel2b=It is installed only for you and needs no administrator. If the program that does the work, fleet, is not on this PC yet, the app offers to install it.
WizardPreparing=Install Fleet
WizardInstalling=Installing Fleet
FinishedHeadingLabel=Fleet is installed
FinishedLabel=You find it in the Start menu. It tells you when there is a new version.
ClickFinish=
ConfirmUninstall=Remove the %1 app from this PC?%n%nOnly the app goes. The program fleet, its configuration and your servers stay as they are.
UninstalledAll=The %1 app was removed.

[Code]
var
  Before: String; { where the version that was there waits until the new one is complete }
  WasOpen: Boolean;

function HasSwitch(Name: String): Boolean;
var
  I: Integer;
begin
  Result := False;
  for I := 1 to ParamCount do
    if CompareText(ParamStr(I), Name) = 0 then Result := True;
end;

{ 1.2.3-beta.4 as numbers that can be compared: a release comes after its trial versions. }
function Packed(Version: String): Int64;
var
  Dash, Last: Integer;
  Rest: String;
begin
  Last := 65535;
  Dash := Pos('-', Version);
  if Dash > 0 then begin
    Rest := Copy(Version, Dash + 1, Length(Version));
    Version := Copy(Version, 1, Dash - 1);
    Last := StrToIntDef(Copy(Rest, Pos('.', Rest) + 1, Length(Rest)), 0);
    if Pos('beta', Rest) = 1 then Last := Last + 10000;
    if Pos('rc', Rest) = 1 then Last := Last + 20000;
  end;
  if not StrToVersion(Version + '.' + IntToStr(Last), Result) then Result := 0;
end;

{ There is no large picture on the last page, so its text starts at the left. }
procedure InitializeWizard;
var
  Gap: Integer;
begin
  WizardForm.WizardBitmapImage2.Visible := False;
  Gap := WizardForm.FinishedHeadingLabel.Left - ScaleX(24);
  WizardForm.FinishedHeadingLabel.Left := ScaleX(24);
  WizardForm.FinishedHeadingLabel.Width := WizardForm.FinishedHeadingLabel.Width + Gap;
  WizardForm.FinishedLabel.Left := ScaleX(24);
  WizardForm.FinishedLabel.Width := WizardForm.FinishedLabel.Width + Gap;
  WizardForm.RunList.Left := ScaleX(24);
  WizardForm.RunList.Width := WizardForm.RunList.Width + Gap;
end;

{ Asks the app to end. It may first ask about changes that are not saved. }
function CloseApp(App: String): Boolean;
var
  Code: Integer;
begin
  Result := True;
  while FileExists(App + '\FleetApp.exe') and Exec(App + '\FleetApp.exe', '--quit', '', SW_SHOWNORMAL, ewWaitUntilTerminated, Code) do begin
    if Code = 2 then WasOpen := True;
    if Code <> 1 then exit;
    if SuppressibleMsgBox('Fleet is still open. Close it, then try again.', mbError, MB_RETRYCANCEL, IDCANCEL) <> IDRETRY then begin
      Result := False;
      exit;
    end;
  end;
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  App: String;
  There: AnsiString;
  Tries: Integer;
begin
  Result := '';
  App := ExpandConstant('{app}\app');
  if not DirExists(App) then exit;
  if LoadStringFromFile(App + '\version.txt', There) and (ComparePackedVersion(Packed(Trim(String(There))), Packed('{#Version}')) > 0) and not HasSwitch('/ALLOWOLDER') then
    if SuppressibleMsgBox('Fleet ' + Trim(String(There)) + ' is installed, and this is the older version {#Version}. Install the older one?', mbConfirmation, MB_YESNO or MB_DEFBUTTON2, IDNO) <> IDYES then begin
      Result := 'Nothing was changed: a newer version of Fleet is installed.';
      exit;
    end;
  if not CloseApp(App) then begin
    Result := 'Fleet is still open. Close it, then try again.';
    exit;
  end;
  { An update that waits is older than what comes now, or the same. }
  DelTree(App + '.next', True, True, True);
  DelTree(App + '.before', True, True, True);
  { Nothing is changed while a file is in use, and what was there can come back. }
  for Tries := 1 to 40 do begin
    if RenameFile(App, App + '.before') then begin
      Before := App + '.before';
      exit;
    end;
    Sleep(250);
  end;
  Result := 'Files of Fleet are in use. Close the programs that use them, or restart the PC, and try again.';
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if (CurStep = ssPostInstall) and (Before <> '') then begin
    DelTree(Before, True, True, True);
    Before := '';
  end;
end;

procedure DeinitializeSetup;
var
  App: String;
begin
  if Before = '' then exit;
  App := Copy(Before, 1, Length(Before) - Length('.before'));
  DelTree(App, True, True, True);
  RenameFile(Before, App);
end;

function ShouldReopen: Boolean;
begin
  Result := WizardSilent and WasOpen;
end;

function LacksWebView: Boolean;
var
  Version: String;
begin
  Result := not ((RegQueryStringValue(HKLM, 'SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}', 'pv', Version)
    or RegQueryStringValue(HKCU, 'Software\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}', 'pv', Version))
    and (Version <> '') and (Version <> '0.0.0.0'));
end;

{ After the question whether to remove the app, before anything is removed. }
procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  App, Settings: String;
  Code: Integer;
begin
  App := ExpandConstant('{app}\app');
  Settings := ExpandConstant('{localappdata}\Fleet\App');
  if CurUninstallStep = usAppMutexCheck then begin
    if not CloseApp(App) then Abort;
    Exec(App + '\FleetApp.exe', '--forget', '', SW_SHOWNORMAL, ewWaitUntilTerminated, Code);
  end;
  if CurUninstallStep <> usPostUninstall then exit;
  RemoveDir(ExpandConstant('{app}')); { it still held the uninstaller when Inno Setup tried }
  { What the app can make again goes in any case. }
  DelTree(Settings + '\terminal', True, True, True);
  DelTree(Settings + '\finish', True, True, True);
  DeleteFile(Settings + '\updates\prepared.json');
  DeleteFile(Settings + '\app.log');
  if HasSwitch('/DELETESETTINGS') or (DirExists(Settings) and (SuppressibleMsgBox('Also delete the settings of the app, such as its colors and columns?' + #13#10#13#10 + 'No keeps them for the next time.', mbConfirmation, MB_YESNO or MB_DEFBUTTON2, IDNO) = IDYES)) then
    DelTree(Settings, True, True, True);
  RemoveDir(Settings);
  RemoveDir(ExtractFileDir(Settings));
end;
