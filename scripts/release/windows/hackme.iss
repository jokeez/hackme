; HackMe Windows installer (Inno Setup 6+) — Miner | Orders (B2B) profiles.
; Build: VERSION=x.y.z bash scripts/release/make_release_bundle.sh && bash scripts/release/windows/build_installer.sh x.y.z
; Wizard art: python3 scripts/release/windows/render_wizard_art.py

#ifndef MyAppVersion
  #define MyAppVersion "0.1.0-dev"
#endif

#ifndef MyAppVersionInfo
  #define MyAppVersionInfo "0.1.0.0"
#endif

#ifndef MyAppPublisher
  #define MyAppPublisher "HackMe Network"
#endif

#ifndef MyAppURL
  #define MyAppURL "https://hackme.tech"
#endif

#ifndef MyAppIconFile
  #define MyAppIconFile "hackme.ico"
#endif

#define MyAppName "HackMe"
#define MyAppExeName "hackme.exe"

[Setup]
AppId={{1E108B0A-CE35-4C48-A548-3E0424A402E2}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppVerName={#MyAppName} {#MyAppVersion}
AppPublisher={#MyAppPublisher}
AppPublisherURL={#MyAppURL}
AppSupportURL={#MyAppURL}
AppUpdatesURL={#MyAppURL}/downloads.html
AppCopyright=Copyright (C) 2026 HackMe contributors
DefaultDirName={localappdata}\{#MyAppName}
DefaultGroupName={#MyAppName}
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=commandline
OutputBaseFilename=HackMe-Setup-{#MyAppVersion}
OutputDir=..\..\..\dist\release_{#MyAppVersion}
Compression=lzma2/ultra64
SolidCompression=yes
WizardStyle=modern
WizardSizePercent=150,140
WizardImageFile=wizard-side.bmp
WizardSmallImageFile=wizard-small.bmp
WizardImageStretch=yes
WizardImageBackColor=$181004
WizardSmallImageBackColor=$181004
SetupIconFile={#MyAppIconFile}
UninstallDisplayIcon={app}\{#MyAppExeName}
UninstallDisplayName={#MyAppName} {#MyAppVersion}
LicenseFile=LICENSE.txt
InfoAfterFile=INSTALLER_AFTER.txt
MinVersion=10.0
ArchitecturesInstallIn64BitMode=x64compatible
VersionInfoVersion={#MyAppVersionInfo}
VersionInfoProductVersion={#MyAppVersionInfo}
VersionInfoCompany={#MyAppPublisher}
VersionInfoDescription={#MyAppName} Miner and B2B Orders installer
VersionInfoProductName={#MyAppName}
SetupLogging=yes
ShowLanguageDialog=no
AlwaysShowDirOnReadyPage=yes
DisableWelcomePage=no

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Messages]
WelcomeLabel2=Setup will install the HackMe node on this PC.%n%nChoose Miner for the public pool, or Orders for B2B Dig campaigns. The pool token is already included.
FinishedLabel=HackMe is installed.%nOpen the Start menu shortcut for the profile you chose.%n%nDashboard: http://127.0.0.1:8080/
WizardInfoAfter=Before you start
InfoAfterLabel=These first steps are here if you need them.
InfoAfterClickLabel=Click Next to finish Setup.

[CustomMessages]
english.ProfilePageTitle=How will you use HackMe?
english.ProfilePageSubtitle=One installer, two products. You can open the other profile later from the Start menu.
english.RbMiner=Miner
english.RbMinerHint=Join the public pool. GPU or CPU hashing, Mining dashboard, and a watchdog.
english.RbOrders=Orders
english.RbOrdersHint=Run a local node for B2B Dig campaigns. Hunt coverage stays on the Linux pool.
english.ProfileNote=Both profiles share one folder. Start menu shortcuts are created for Miner and Orders.
english.GpuPageTitle=Graphics and mining backend
english.GpuPageSubtitle=Choose the worker backend for this PC.
english.GpuDetected=Graphics:
english.GpuDetectSkipped=No discrete GPU found. Auto stays selected.
english.GpuTip=Tip:
english.GpuTipDefault=Leave Auto selected unless you want to pin a backend.
english.RbAuto=Auto, recommended
english.RbAutoHint=Use the best backend this PC can run.
english.RbCuda=NVIDIA CUDA
english.RbCudaHint=NVIDIA hashing when the CUDA worker is included.
english.RbCudaHintOpenCL=This installer uses OpenCL for NVIDIA cards.
english.RbOpenCL=AMD or Intel OpenCL
english.RbOpenCLHint=AMD and Intel graphics, and NVIDIA when CUDA is absent.
english.RbCpu=CPU only
english.RbCpuHint=Hash on the processor only.
english.CudaNote=This Windows installer has no CUDA worker. NVIDIA uses OpenCL here. Full CUDA speed is on Linux and HackMe OS.
english.TaskLaunchMiner=Start HackMe Miner when setup finishes
english.TaskLaunchOrders=Start HackMe Orders when setup finishes
english.TaskToolchains=Install Dig toolchains (Zig, TinyGo, Node, Rust)
english.TaskDesktop=Create a desktop shortcut
english.TaskAutostart=Start the miner when Windows starts
english.GroupAfter=After install
english.GroupStartup=Startup
english.GroupDev=B2B and Dig
english.RunMiner=Launch HackMe Miner
english.RunOrders=Launch HackMe Orders
english.EnvWriteFailed=HackMe could not write hackme.env. Open Configure miner from the Start menu.

[Tasks]
Name: "desktopicon"; Description: "{cm:TaskDesktop}"; GroupDescription: "{cm:AdditionalIcons}"; Flags: checkedonce
Name: "launchminer"; Description: "{cm:TaskLaunchMiner}"; GroupDescription: "{cm:GroupAfter}"; Flags: checkedonce
Name: "launchorders"; Description: "{cm:TaskLaunchOrders}"; GroupDescription: "{cm:GroupAfter}"; Flags: unchecked
Name: "autostart"; Description: "{cm:TaskAutostart}"; GroupDescription: "{cm:GroupStartup}"; Flags: unchecked
Name: "toolchains"; Description: "{cm:TaskToolchains}"; GroupDescription: "{cm:GroupDev}"; Flags: unchecked

[Files]
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\{#MyAppExeName}"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\workerpoh.exe"; DestDir: "{app}"; Flags: ignoreversion
; OpenCL worker REQUIRED (AMD) — release bundle fails closed if missing; do not skip.
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\workerpoh-opencl.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\workerpoh-cuda.exe"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\workerpoh-cuda.exe"; Flags: dontcopy skipifsourcedoesntexist
; Hybrid Dig process-mode + dedicated diggers — REQUIRED (no skipifsourcedoesntexist:
; silent omit broke Dig OOTB on Setup while ZIP still had the binary).
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\workerfuzz.exe"; DestDir: "{app}"; Flags: ignoreversion
; No-cgo WASM validate child (CUDA/OpenCL workers must not self-reexec under RLIMIT_AS).
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\hackme-wasm-check.exe"; DestDir: "{app}"; Flags: ignoreversion

Source: "..\..\..\dist\release_{#MyAppVersion}\windows\repair_hackme_env.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\repair_fair_env.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\fleetplan.exe"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\minersign.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\pool.miner.token"; DestDir: "{app}"; Flags: ignoreversion
; Scoped Orders publish token, same file the portable ZIP already ships.
; Prepaid hub secret stays off the customer installer.
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\pool.orders.token.example"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\pool.orders.token"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\hackme.ico"; DestDir: "{app}"; Flags: ignoreversion
; Public verify key for Check for updates. The private sign key never ships.
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\hackme_update_ed25519.pub.pem"; DestDir: "{app}"; Flags: ignoreversion
; Stock Windows has no openssl. Require-mode self-update verifies with this helper.
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\hackme-update-verify.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\detect_gpu.ps1"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\write_hackme_env.ps1"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\update_hackme_miner.ps1"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\update_hackme_miner.bat"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\setup_hackme_miner.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\start_hackme_miner.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\start_hackme_orders.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\autostart_pool_worker.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\watchdog_pool_worker.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\run_watchdog_hidden.vbs"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\start_hackme_public_pool.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\start_hackme_dashboard.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\desktop_open_dashboard.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\start_hackme_desktop_mode.bat"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\stop_hackme_desktop_mode.bat"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\status_hackme_desktop_mode.bat"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\hackme_autostart_boot.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\env.public_pool.example"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\MINER_WINDOWS_ONE_CLICK.md"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\RELEASE_QUICKSTART.md"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\README.md"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\install_from_code_toolchains.bat"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\install_from_code_toolchains.ps1"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\hackme-fuzzing.exe"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "..\..\..\dist\release_{#MyAppVersion}\windows\hackme-fuzzing-build.exe"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "Install-HackMe.ps1"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "HackMe-Install.cmd"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "detect_gpu.ps1"; Flags: dontcopy

[Dirs]
Name: "{app}\logs"; Permissions: users-modify
Name: "{app}\data"; Permissions: users-modify
Name: "{app}\logs\orders"; Permissions: users-modify

[Icons]
Name: "{group}\{#MyAppName} Miner"; Filename: "{app}\start_hackme_miner.bat"; WorkingDir: "{app}"; IconFilename: "{app}\{#MyAppExeName}"; Comment: "Public pool miner — hackme.tech"
Name: "{group}\{#MyAppName} Orders"; Filename: "{app}\start_hackme_orders.bat"; WorkingDir: "{app}"; IconFilename: "{app}\{#MyAppExeName}"; Comment: "B2B Dig orders — Hunt coverage runs on Linux pool"
Name: "{group}\{#MyAppName} Dashboard"; Filename: "{app}\start_hackme_dashboard.bat"; WorkingDir: "{app}"; IconFilename: "{app}\{#MyAppExeName}"; Comment: "Open the local dashboard with a launcher session"
Name: "{group}\Configure miner"; Filename: "{app}\setup_hackme_miner.bat"; WorkingDir: "{app}"; IconFilename: "{app}\{#MyAppExeName}"
Name: "{group}\Check for updates"; Filename: "{app}\update_hackme_miner.bat"; WorkingDir: "{app}"; IconFilename: "{app}\{#MyAppExeName}"; Comment: "Fetch latest.json and update HackMe (keeps hackme.env)"
Name: "{group}\Repair miner env"; Filename: "{app}\repair_fair_env.bat"; WorkingDir: "{app}"; IconFilename: "{app}\{#MyAppExeName}"; Comment: "Refresh hackme.env (fair pool settings)"
Name: "{group}\Readme — first steps"; Filename: "{app}\MINER_WINDOWS_ONE_CLICK.md"; IconFilename: "{app}\{#MyAppExeName}"
Name: "{group}\{cm:UninstallProgram,{#MyAppName}}"; Filename: "{uninstallexe}"
Name: "{autodesktop}\{#MyAppName} Miner"; Filename: "{app}\start_hackme_miner.bat"; Tasks: desktopicon; Check: IsMinerProfile; WorkingDir: "{app}"; IconFilename: "{app}\{#MyAppExeName}"
Name: "{autodesktop}\{#MyAppName} Orders"; Filename: "{app}\start_hackme_orders.bat"; Tasks: desktopicon; Check: IsOrdersProfile; WorkingDir: "{app}"; IconFilename: "{app}\{#MyAppExeName}"

[Registry]
Root: HKCU; Subkey: "Software\{#MyAppPublisher}\{#MyAppName}"; ValueType: string; ValueName: "Version"; ValueData: "{#MyAppVersion}"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\{#MyAppPublisher}\{#MyAppName}"; ValueType: string; ValueName: "InstallPath"; ValueData: "{app}"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\{#MyAppPublisher}\{#MyAppName}"; ValueType: string; ValueName: "InstallProfile"; ValueData: "{code:GetInstallProfile}"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\{#MyAppPublisher}\{#MyAppName}"; ValueType: string; ValueName: "GpuBackend"; ValueData: "{code:GetGpuBackendChoice}"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "HackMeNode"; ValueData: """{app}\hackme_autostart_boot.bat"""; Flags: uninsdeletevalue; Tasks: autostart

[Run]
Filename: "{app}\start_hackme_miner.bat"; Description: "{cm:RunMiner}"; Flags: nowait postinstall skipifsilent; Tasks: launchminer; Check: IsMinerProfile
Filename: "{app}\start_hackme_orders.bat"; Description: "{cm:RunOrders}"; Flags: nowait postinstall skipifsilent; Tasks: launchorders; Check: IsOrdersProfile

[UninstallDelete]
Type: filesandordirs; Name: "{app}\logs"
Type: filesandordirs; Name: "{app}\toolchains"
Type: dirifempty; Name: "{app}"

[Code]
var
  ProfilePage: TWizardPage;
  FrameMiner, FrameOrders: TPanel;
  CardMiner, CardOrders: TPanel;
  AccentMiner, AccentOrders: TPanel;
  RbMiner, RbOrders: TNewRadioButton;
  LblMinerHint, LblOrdersHint, LblProfileNote: TNewStaticText;
  InstallProfile: String;
  GpuPage: TWizardPage;
  StatusPanel: TPanel;
  FrameAuto, FrameCuda, FrameOpenCL, FrameCpu: TPanel;
  CardAuto, CardCuda, CardOpenCL, CardCpu: TPanel;
  AccentAuto, AccentCuda, AccentOpenCL, AccentCpu: TPanel;
  LblDetected, LblTip, LblCudaNote: TNewStaticText;
  LblAutoHint, LblCudaHint, LblOpenCLHint, LblCpuHint: TNewStaticText;
  RbAuto, RbCuda, RbOpenCL, RbCpu: TNewRadioButton;
  GpuSummary, GpuTip, GpuBackendChoice: String;
  GpuDetectDone: Boolean;
  CudaWorkerPresent: Boolean;

function GetGpuBackendChoice(Param: String): String;
begin
  Result := GpuBackendChoice;
end;

function GetInstallProfile(Param: String): String;
begin
  Result := InstallProfile;
end;

function IsMinerProfile: Boolean;
begin
  Result := (InstallProfile = 'miner');
end;

function IsOrdersProfile: Boolean;
begin
  Result := (InstallProfile = 'orders');
end;

function PosFrom(const SubStr, S: String; Start: Integer): Integer;
var
  T: String;
begin
  if Start < 1 then Start := 1;
  T := Copy(S, Start, MaxInt);
  Result := Pos(SubStr, T);
  if Result <> 0 then
    Result := Result + Start - 1;
end;

function ExtractJsonField(const Json, Key: String): String;
var
  P, Q: Integer;
  Needle: String;
begin
  Result := '';
  Needle := '"' + Key + '":';
  P := Pos(Needle, Json);
  if P = 0 then Exit;
  P := PosFrom('"', Json, P + Length(Needle));
  if P = 0 then Exit;
  Q := PosFrom('"', Json, P + 1);
  if Q > P then Result := Copy(Json, P + 1, Q - P - 1);
end;

function ExtractJsonFirstTip(const Json: String): String;
var
  P, Q: Integer;
begin
  Result := '';
  P := Pos('"tips":', Json);
  if P = 0 then Exit;
  P := PosFrom('"', Json, P + 7);
  if P = 0 then Exit;
  Q := PosFrom('"', Json, P + 1);
  if Q > P then Result := Copy(Json, P + 1, Q - P - 1);
end;

function GpuSummaryLooksNvidia(const S: String): Boolean;
var
  L: String;
begin
  L := LowerCase(S);
  Result := (Pos('nvidia', L) > 0) or (Pos('geforce', L) > 0) or (Pos('rtx', L) > 0) or (Pos('gtx', L) > 0);
end;

procedure ApplyGpuDetectTip(const Json: String);
var
  Tip: String;
begin
  Tip := ExtractJsonFirstTip(Json);
  if Tip <> '' then
    GpuTip := Tip
  else if GpuSummaryLooksNvidia(GpuSummary) then
    GpuTip := ExpandConstant('{cm:CudaNote}')
  else
    GpuTip := ExpandConstant('{cm:GpuTipDefault}');
end;

procedure RunGpuDetect;
var
  TmpJson, Ps1, Cmd, Summary: String;
  S: AnsiString;
  ResultCode: Integer;
begin
  GpuSummary := '';
  GpuTip := ExpandConstant('{cm:GpuTipDefault}');
  TmpJson := ExpandConstant('{tmp}\hackme_gpu_detect.json');
  Ps1 := ExpandConstant('{tmp}\detect_gpu.ps1');
  if not FileExists(Ps1) then Exit;
  Cmd := '-NoProfile -ExecutionPolicy Bypass -File "' + Ps1 + '" -OutFile "' + TmpJson + '"';
  if Exec('powershell.exe', Cmd, '', SW_HIDE, ewWaitUntilTerminated, ResultCode) and FileExists(TmpJson) then
  begin
    if LoadStringFromFile(TmpJson, S) then
    begin
      Summary := ExtractJsonField(String(S), 'summary');
      if Summary <> '' then
        GpuSummary := Summary
      else
        GpuSummary := 'GPU detected';
      ApplyGpuDetectTip(String(S));
    end;
  end;
  if GpuSummary = '' then
    GpuSummary := ExpandConstant('{cm:GpuDetectSkipped}');
end;

procedure RefreshGpuPageText;
begin
  if Assigned(LblDetected) then
  begin
    if GpuSummary = ExpandConstant('{cm:GpuDetectSkipped}') then
      LblDetected.Caption := GpuSummary
    else
      LblDetected.Caption := ExpandConstant('{cm:GpuDetected}') + ' ' + GpuSummary;
  end;
  if Assigned(LblTip) then
  begin
    if (GpuTip = '') or (GpuTip = ExpandConstant('{cm:GpuTipDefault}')) then
      LblTip.Caption := ''
    else
      LblTip.Caption := GpuTip;
  end;
  if Assigned(LblCudaHint) then
  begin
    if CudaWorkerPresent then
      LblCudaHint.Caption := ExpandConstant('{cm:RbCudaHint}')
    else
      LblCudaHint.Caption := ExpandConstant('{cm:RbCudaHintOpenCL}');
  end;
  if Assigned(LblCudaNote) then
    LblCudaNote.Visible := (not CudaWorkerPresent) and GpuSummaryLooksNvidia(GpuSummary);
end;

procedure SyncProfileChoice;
begin
  if Assigned(RbOrders) and RbOrders.Checked then
    InstallProfile := 'orders'
  else
    InstallProfile := 'miner';
end;

procedure PaintChoice(Frame, Fill, Accent: TPanel; Selected: Boolean; AccentColor, FillColor: TColor);
begin
  if not Assigned(Frame) then Exit;
  if Selected then
  begin
    Frame.Color := AccentColor;
    Fill.Color := FillColor;
    Accent.Color := AccentColor;
  end
  else
  begin
    Frame.Color := $00D8DEE3;
    Fill.Color := $00F6F7F8;
    Accent.Color := $00C5CED4;
  end;
end;

procedure PaintProfileCards;
begin
  PaintChoice(FrameMiner, CardMiner, AccentMiner, InstallProfile <> 'orders', $00C4A80E, $00F8F4E7);
  PaintChoice(FrameOrders, CardOrders, AccentOrders, InstallProfile = 'orders', $0078C43A, $00EEF8F1);
end;

procedure ProfileRadioClick(Sender: TObject);
begin
  if Sender = RbMiner then
    RbOrders.Checked := False
  else if Sender = RbOrders then
    RbMiner.Checked := False;
  if (not RbMiner.Checked) and (not RbOrders.Checked) then
    RbMiner.Checked := True;
  SyncProfileChoice;
  PaintProfileCards;
end;

procedure SelectMinerCard(Sender: TObject);
begin
  RbOrders.Checked := False;
  RbMiner.Checked := True;
  ProfileRadioClick(RbMiner);
end;

procedure SelectOrdersCard(Sender: TObject);
begin
  RbMiner.Checked := False;
  RbOrders.Checked := True;
  ProfileRadioClick(RbOrders);
end;

procedure ApplyProfileTaskDefaults;
begin
  SyncProfileChoice;
  if IsOrdersProfile then
    WizardSelectTasks('launchorders,toolchains,!launchminer,!autostart')
  else
    WizardSelectTasks('launchminer,!launchorders');
end;

procedure PaintGpuCards;
begin
  if not Assigned(CardAuto) then Exit;
  PaintChoice(FrameAuto, CardAuto, AccentAuto, RbAuto.Checked, $00C4A80E, $00F8F4E7);
  PaintChoice(FrameCuda, CardCuda, AccentCuda, RbCuda.Checked, $00C4A80E, $00F8F4E7);
  PaintChoice(FrameOpenCL, CardOpenCL, AccentOpenCL, RbOpenCL.Checked, $00C4A80E, $00F8F4E7);
  PaintChoice(FrameCpu, CardCpu, AccentCpu, RbCpu.Checked, $00C4A80E, $00F8F4E7);
end;

procedure GpuRadioClick(Sender: TObject);
begin
  if Sender <> RbAuto then RbAuto.Checked := False;
  if Sender <> RbCuda then RbCuda.Checked := False;
  if Sender <> RbOpenCL then RbOpenCL.Checked := False;
  if Sender <> RbCpu then RbCpu.Checked := False;
  if Sender = RbCuda then RbCuda.Checked := True
  else if Sender = RbOpenCL then RbOpenCL.Checked := True
  else if Sender = RbCpu then RbCpu.Checked := True
  else RbAuto.Checked := True;
  PaintGpuCards;
end;

procedure SelectGpuAuto(Sender: TObject);
begin
  GpuRadioClick(RbAuto);
end;

procedure SelectGpuCuda(Sender: TObject);
begin
  GpuRadioClick(RbCuda);
end;

procedure SelectGpuOpenCL(Sender: TObject);
begin
  GpuRadioClick(RbOpenCL);
end;

procedure SelectGpuCpu(Sender: TObject);
begin
  GpuRadioClick(RbCpu);
end;

procedure StyleRadio(Btn: TNewRadioButton);
begin
  Btn.Font.Name := 'Segoe UI';
  Btn.Font.Size := 11;
  Btn.Font.Style := [fsBold];
  Btn.Font.Color := $00282018;
end;

procedure StyleHint(Lbl: TNewStaticText);
begin
  Lbl.Font.Name := 'Segoe UI';
  Lbl.Font.Size := 9;
  Lbl.Font.Color := $00544A3E;
  Lbl.AutoSize := False;
  Lbl.WordWrap := True;
end;

procedure MakeChoiceCard(Page: TWizardPage; var Frame, Fill, Accent: TPanel; Top, Height: Integer);
var
  W: Integer;
begin
  W := Page.SurfaceWidth;
  Frame := TPanel.Create(Page);
  Frame.Parent := Page.Surface;
  Frame.Left := 0;
  Frame.Top := Top;
  Frame.Width := W;
  Frame.Height := Height;
  Frame.BevelOuter := bvNone;
  Frame.ParentBackground := False;

  Fill := TPanel.Create(Page);
  Fill.Parent := Frame;
  Fill.Left := 1;
  Fill.Top := 1;
  Fill.Width := W - 2;
  Fill.Height := Height - 2;
  Fill.BevelOuter := bvNone;
  Fill.ParentBackground := False;

  Accent := TPanel.Create(Page);
  Accent.Parent := Fill;
  Accent.Left := 0;
  Accent.Top := 0;
  Accent.Width := 6;
  Accent.Height := Fill.Height;
  Accent.BevelOuter := bvNone;
  Accent.ParentBackground := False;
end;

procedure PlaceRadio(Page: TWizardPage; ParentPanel: TPanel; var Btn: TNewRadioButton; const Caption: String);
begin
  Btn := TNewRadioButton.Create(Page);
  Btn.Parent := ParentPanel;
  Btn.Left := 20;
  Btn.Top := 10;
  Btn.Width := ParentPanel.Width - 32;
  Btn.Height := 22;
  Btn.Caption := Caption;
  StyleRadio(Btn);
end;

procedure PlaceHint(Page: TWizardPage; ParentPanel: TPanel; var Lbl: TNewStaticText; const Caption: String);
begin
  Lbl := TNewStaticText.Create(Page);
  Lbl.Parent := ParentPanel;
  Lbl.Left := 40;
  Lbl.Top := 34;
  Lbl.Width := ParentPanel.Width - 54;
  Lbl.Height := 32;
  Lbl.Caption := Caption;
  StyleHint(Lbl);
end;

procedure InitializeWizard;
var
  TopY, CardH, Gap: Integer;
begin
  InstallProfile := 'miner';
  GpuBackendChoice := 'auto';
  CudaWorkerPresent := False;
  try
    ExtractTemporaryFile('workerpoh-cuda.exe');
    CudaWorkerPresent := True;
  except
    CudaWorkerPresent := False;
  end;

  WizardForm.WelcomeLabel2.Font.Name := 'Segoe UI';
  WizardForm.FinishedLabel.Font.Name := 'Segoe UI';

  ProfilePage := CreateCustomPage(wpWelcome,
    ExpandConstant('{cm:ProfilePageTitle}'),
    ExpandConstant('{cm:ProfilePageSubtitle}'));

  CardH := 88;
  Gap := 12;
  TopY := 6;

  MakeChoiceCard(ProfilePage, FrameMiner, CardMiner, AccentMiner, TopY, CardH);
  PlaceRadio(ProfilePage, CardMiner, RbMiner, ExpandConstant('{cm:RbMiner}'));
  RbMiner.Checked := True;
  RbMiner.OnClick := @ProfileRadioClick;
  PlaceHint(ProfilePage, CardMiner, LblMinerHint, ExpandConstant('{cm:RbMinerHint}'));
  FrameMiner.OnClick := @SelectMinerCard;
  CardMiner.OnClick := @SelectMinerCard;
  AccentMiner.OnClick := @SelectMinerCard;
  LblMinerHint.OnClick := @SelectMinerCard;

  TopY := TopY + CardH + Gap;
  MakeChoiceCard(ProfilePage, FrameOrders, CardOrders, AccentOrders, TopY, CardH);
  PlaceRadio(ProfilePage, CardOrders, RbOrders, ExpandConstant('{cm:RbOrders}'));
  RbOrders.OnClick := @ProfileRadioClick;
  PlaceHint(ProfilePage, CardOrders, LblOrdersHint, ExpandConstant('{cm:RbOrdersHint}'));
  FrameOrders.OnClick := @SelectOrdersCard;
  CardOrders.OnClick := @SelectOrdersCard;
  AccentOrders.OnClick := @SelectOrdersCard;
  LblOrdersHint.OnClick := @SelectOrdersCard;

  LblProfileNote := TNewStaticText.Create(ProfilePage);
  LblProfileNote.Parent := ProfilePage.Surface;
  LblProfileNote.Left := 2;
  LblProfileNote.Top := TopY + CardH + 16;
  LblProfileNote.Width := ProfilePage.SurfaceWidth - 4;
  LblProfileNote.Height := 44;
  LblProfileNote.Caption := ExpandConstant('{cm:ProfileNote}');
  StyleHint(LblProfileNote);
  LblProfileNote.Font.Size := 9;

  PaintProfileCards;

  GpuPage := CreateCustomPage(wpSelectTasks, ExpandConstant('{cm:GpuPageTitle}'), ExpandConstant('{cm:GpuPageSubtitle}'));

  StatusPanel := TPanel.Create(GpuPage);
  StatusPanel.Parent := GpuPage.Surface;
  StatusPanel.Left := 0;
  StatusPanel.Top := 0;
  StatusPanel.Width := GpuPage.SurfaceWidth;
  StatusPanel.Height := 52;
  StatusPanel.BevelOuter := bvNone;
  StatusPanel.ParentBackground := False;
  StatusPanel.Color := $00F4F7F8;

  LblDetected := TNewStaticText.Create(GpuPage);
  LblDetected.Parent := StatusPanel;
  LblDetected.Left := 12;
  LblDetected.Top := 8;
  LblDetected.Width := StatusPanel.Width - 24;
  LblDetected.Height := 18;
  LblDetected.AutoSize := False;
  LblDetected.WordWrap := True;
  LblDetected.Caption := ExpandConstant('{cm:GpuDetected}');
  LblDetected.Font.Name := 'Segoe UI';
  LblDetected.Font.Size := 9;
  LblDetected.Font.Style := [fsBold];
  LblDetected.Font.Color := $00282018;

  LblTip := TNewStaticText.Create(GpuPage);
  LblTip.Parent := StatusPanel;
  LblTip.Left := 12;
  LblTip.Top := 28;
  LblTip.Width := StatusPanel.Width - 24;
  LblTip.Height := 18;
  LblTip.AutoSize := False;
  LblTip.WordWrap := True;
  LblTip.Font.Name := 'Segoe UI';
  LblTip.Font.Size := 8;
  LblTip.Font.Color := $00544A3E;

  CardH := 58;
  Gap := 8;
  TopY := 64;

  MakeChoiceCard(GpuPage, FrameAuto, CardAuto, AccentAuto, TopY, CardH);
  PlaceRadio(GpuPage, CardAuto, RbAuto, ExpandConstant('{cm:RbAuto}'));
  RbAuto.Checked := True;
  RbAuto.OnClick := @GpuRadioClick;
  PlaceHint(GpuPage, CardAuto, LblAutoHint, ExpandConstant('{cm:RbAutoHint}'));
  FrameAuto.OnClick := @SelectGpuAuto;
  CardAuto.OnClick := @SelectGpuAuto;
  AccentAuto.OnClick := @SelectGpuAuto;
  LblAutoHint.OnClick := @SelectGpuAuto;

  TopY := TopY + CardH + Gap;
  MakeChoiceCard(GpuPage, FrameCuda, CardCuda, AccentCuda, TopY, CardH);
  PlaceRadio(GpuPage, CardCuda, RbCuda, ExpandConstant('{cm:RbCuda}'));
  RbCuda.OnClick := @GpuRadioClick;
  PlaceHint(GpuPage, CardCuda, LblCudaHint, ExpandConstant('{cm:RbCudaHint}'));
  FrameCuda.OnClick := @SelectGpuCuda;
  CardCuda.OnClick := @SelectGpuCuda;
  AccentCuda.OnClick := @SelectGpuCuda;
  LblCudaHint.OnClick := @SelectGpuCuda;

  TopY := TopY + CardH + Gap;
  MakeChoiceCard(GpuPage, FrameOpenCL, CardOpenCL, AccentOpenCL, TopY, CardH);
  PlaceRadio(GpuPage, CardOpenCL, RbOpenCL, ExpandConstant('{cm:RbOpenCL}'));
  RbOpenCL.OnClick := @GpuRadioClick;
  PlaceHint(GpuPage, CardOpenCL, LblOpenCLHint, ExpandConstant('{cm:RbOpenCLHint}'));
  FrameOpenCL.OnClick := @SelectGpuOpenCL;
  CardOpenCL.OnClick := @SelectGpuOpenCL;
  AccentOpenCL.OnClick := @SelectGpuOpenCL;
  LblOpenCLHint.OnClick := @SelectGpuOpenCL;

  TopY := TopY + CardH + Gap;
  MakeChoiceCard(GpuPage, FrameCpu, CardCpu, AccentCpu, TopY, CardH);
  PlaceRadio(GpuPage, CardCpu, RbCpu, ExpandConstant('{cm:RbCpu}'));
  RbCpu.OnClick := @GpuRadioClick;
  PlaceHint(GpuPage, CardCpu, LblCpuHint, ExpandConstant('{cm:RbCpuHint}'));
  FrameCpu.OnClick := @SelectGpuCpu;
  CardCpu.OnClick := @SelectGpuCpu;
  AccentCpu.OnClick := @SelectGpuCpu;
  LblCpuHint.OnClick := @SelectGpuCpu;

  PaintGpuCards;

  LblCudaNote := TNewStaticText.Create(GpuPage);
  LblCudaNote.Parent := GpuPage.Surface;
  LblCudaNote.Left := 2;
  LblCudaNote.Top := TopY + CardH + 8;
  LblCudaNote.Width := GpuPage.SurfaceWidth - 4;
  LblCudaNote.Height := 36;
  LblCudaNote.AutoSize := False;
  LblCudaNote.WordWrap := True;
  LblCudaNote.Caption := ExpandConstant('{cm:CudaNote}');
  LblCudaNote.Font.Name := 'Segoe UI';
  LblCudaNote.Font.Size := 8;
  LblCudaNote.Font.Color := $00544A3E;
  LblCudaNote.Visible := False;

  RefreshGpuPageText;
  GpuDetectDone := False;
end;

function ShouldSkipPage(PageID: Integer): Boolean;
begin
  Result := False;
  if Assigned(GpuPage) and (PageID = GpuPage.ID) then
    Result := IsOrdersProfile;
end;

function NextButtonClick(CurPageID: Integer): Boolean;
begin
  Result := True;
  if Assigned(ProfilePage) and (CurPageID = ProfilePage.ID) then
  begin
    SyncProfileChoice;
    ApplyProfileTaskDefaults;
  end;
  if Assigned(GpuPage) and (CurPageID = GpuPage.ID) then
  begin
    if RbCuda.Checked then GpuBackendChoice := 'cuda'
    else if RbOpenCL.Checked then GpuBackendChoice := 'opencl'
    else if RbCpu.Checked then GpuBackendChoice := 'cpu'
    else GpuBackendChoice := 'auto';
  end;
end;

procedure CurPageChanged(CurPageID: Integer);
begin
  if Assigned(ProfilePage) and (CurPageID = ProfilePage.ID) then
    PaintProfileCards;
  if Assigned(GpuPage) and (CurPageID = GpuPage.ID) then
  begin
    if not GpuDetectDone then
    begin
      GpuDetectDone := True;
      try
        ExtractTemporaryFile('detect_gpu.ps1');
        RunGpuDetect;
      except
        GpuSummary := ExpandConstant('{cm:GpuDetectSkipped}');
      end;
    end;
    RefreshGpuPageText;
    PaintGpuCards;
  end;
end;

procedure CurStepChanged(CurStep: TSetupStep);
var
  ResultCode: Integer;
  AppDir, PsWrite, PsDetect, Cmd: String;
begin
  if CurStep = ssPostInstall then
  begin
    SyncProfileChoice;
    AppDir := ExpandConstant('{app}');

    if IsMinerProfile then
    begin
      PsDetect := AppDir + '\detect_gpu.ps1';
      PsWrite := AppDir + '\write_hackme_env.ps1';
      if FileExists(PsDetect) then
      begin
        Cmd := '-NoProfile -ExecutionPolicy Bypass -File "' + PsDetect + '" -OutFile "' + AppDir + '\gpu_detect.json"';
        Exec('powershell.exe', Cmd, AppDir, SW_HIDE, ewWaitUntilTerminated, ResultCode);
      end;
      if FileExists(PsWrite) then
      begin
        Cmd := '-NoProfile -ExecutionPolicy Bypass -File "' + PsWrite + '" -InstallDir "' + AppDir + '" -GpuBackend ' + GpuBackendChoice + ' -NonInteractive';
        if not Exec('powershell.exe', Cmd, AppDir, SW_HIDE, ewWaitUntilTerminated, ResultCode) then
          MsgBox(ExpandConstant('{cm:EnvWriteFailed}'), mbError, MB_OK);
      end
      else
      begin
        Cmd := '/c set HACKME_SETUP_NONINTERACTIVE=1&& set HACKME_GPU_BACKEND_CHOICE=' + GpuBackendChoice + '&& call "' + AppDir + '\setup_hackme_miner.bat"';
        Exec(ExpandConstant('{cmd}'), Cmd, AppDir, SW_HIDE, ewWaitUntilTerminated, ResultCode);
      end;
    end;

    if WizardIsTaskSelected('toolchains') then
    begin
      if FileExists(AppDir + '\install_from_code_toolchains.ps1') then
      begin
        Cmd := '-NoProfile -ExecutionPolicy Bypass -File "' + AppDir + '\install_from_code_toolchains.ps1" -AppDir "' + AppDir + '"';
        Exec('powershell.exe', Cmd, AppDir, SW_SHOW, ewWaitUntilTerminated, ResultCode);
      end;
    end;
  end;
end;
