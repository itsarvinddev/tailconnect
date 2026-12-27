; TailConnect NSIS Installer (Per-User, Zero-UAC, GPL-3.0-only)
!define APP_NAME "TailConnect"
!define APP_DIR "TailAssist"
!define APP_ID "dev.itsarvind.tailassist"
!ifndef APP_VERSION
  !define APP_VERSION "0.1.0"
!endif
!ifndef STAGE_DIR
  !define STAGE_DIR "."
!endif
!ifndef OUT_FILE
  !define OUT_FILE "${APP_NAME}-Setup.exe"
!endif

Unicode True
!include "LogicLib.nsh"
!include "nsDialogs.nsh"
!include "Win\COM.nsh"
!include "x64.nsh"

Name "${APP_NAME} ${APP_VERSION}"
OutFile "${OUT_FILE}"
InstallDir "$LOCALAPPDATA\${APP_DIR}"
InstallDirRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "InstallLocation"
RequestExecutionLevel user
Icon "${STAGE_DIR}\tailassist.ico"
UninstallIcon "${STAGE_DIR}\tailassist.ico"

; NSIS !uninstfinalize runs after uninstaller generation so it can be signed and verified before embedding in Setup.
!ifdef TAILCONNECT_SIGN_SCRIPT
  !uninstfinalize 'powershell.exe -NoProfile -NonInteractive -File "${TAILCONNECT_SIGN_SCRIPT}" -Uninstaller "%1"' = 0
!endif

Page directory
Page custom UsageStatsPageCreate UsageStatsPageLeave ": Usage statistics"
Page instfiles
UninstPage uninstConfirm
UninstPage instfiles

!define STATS_PRIVACY_URL "https://tailconnect.com/docs/reference/privacy"

Var UsageStatsCheckbox
Var UsageStatsChoice
Var UsageStatsAsked
Var StatsDataDir

Function ResolveStatsDataDir
  StrCpy $StatsDataDir "$APPDATA\tailconnect"
  ${IfNot} ${FileExists} "$StatsDataDir\telemetry.json"
  ${AndIf} ${FileExists} "$APPDATA\tailassist\*.*"
    StrCpy $StatsDataDir "$APPDATA\tailassist"
  ${EndIf}
FunctionEnd

Function LoadUsageStatsChoice
  Call ResolveStatsDataDir
  StrCpy $UsageStatsChoice "on"
  ClearErrors
  FileOpen $0 "$StatsDataDir\telemetry.json" r
  ${IfNot} ${Errors}
    ${Do}
      ClearErrors
      FileRead $0 $1
      ${If} ${Errors}
        ${ExitDo}
      ${EndIf}
      StrCpy $2 $1 18
      ${If} $2 == '  "enabled": false'
        StrCpy $UsageStatsChoice "off"
      ${EndIf}
    ${Loop}
    FileClose $0
  ${EndIf}
  ClearErrors
  FileOpen $0 "$StatsDataDir\telemetry-choice" r
  ${IfNot} ${Errors}
    FileRead $0 $1
    FileClose $0
    StrCpy $2 $1 3
    ${If} $2 == "off"
      StrCpy $UsageStatsChoice "off"
    ${Else}
      StrCpy $2 $1 2
      ${If} $2 == "on"
        StrCpy $UsageStatsChoice "on"
      ${EndIf}
    ${EndIf}
  ${EndIf}
  ClearErrors
FunctionEnd

Function OpenPrivacyPolicy
  ExecShell "open" "${STATS_PRIVACY_URL}"
FunctionEnd

Function UsageStatsPageCreate
  ${If} $UsageStatsAsked != "1"
    Call LoadUsageStatsChoice
  ${EndIf}
  nsDialogs::Create 1018
  Pop $0
  ${If} $0 == error
    Abort
  ${EndIf}
  ${NSD_CreateLabel} 0 0 100% 54u "${APP_NAME} can send anonymous usage statistics so we can see which versions are in use and which crashes to fix: a daily report (app version, operating system, processor type and a random installation ID that changes monthly), a summary when a meeting you host ends (size and length as ranges, connection type) and crash reports (error type and code locations)."
  Pop $0
  ${NSD_CreateLabel} 0 56u 100% 27u "Reports contain no names, email addresses, computer names, room details, screen content, audio, chat, clipboard contents or file names. IP addresses are not stored."
  Pop $0
  ${NSD_CreateCheckbox} 0 86u 100% 12u "Share anonymous usage statistics"
  Pop $UsageStatsCheckbox
  ${If} $UsageStatsChoice == "off"
    ${NSD_Uncheck} $UsageStatsCheckbox
  ${Else}
    ${NSD_Check} $UsageStatsCheckbox
  ${EndIf}
  ${NSD_CreateLabel} 0 101u 100% 17u "You can change this later in the app: open Settings, then People and privacy."
  Pop $0
  ${NSD_CreateLink} 0 122u 100% 12u "Read the privacy policy"
  Pop $0
  ${NSD_OnClick} $0 OpenPrivacyPolicy
  ${NSD_OnBack} UsageStatsPageLeave
  nsDialogs::Show
FunctionEnd

Function UsageStatsPageLeave
  ${NSD_GetState} $UsageStatsCheckbox $0
  ${If} $0 == ${BST_CHECKED}
    StrCpy $UsageStatsChoice "on"
  ${Else}
    StrCpy $UsageStatsChoice "off"
  ${EndIf}
  StrCpy $UsageStatsAsked "1"
FunctionEnd

!macro RemoveOwnedShortcut LINK EXE
  ${If} ${FileExists} "${LINK}"
    !insertmacro ComHlpr_CreateInProcInstance ${CLSID_ShellLink} ${IID_IShellLink} r0 ""
    ${If} $0 P<> 0
      ${IUnknown::QueryInterface} $0 '("${IID_IPersistFile}",.r1)'
      ${If} $1 P<> 0
        ${IPersistFile::Load} $1 '("${LINK}",${STGM_READ}).r2'
        ${If} $2 = 0
          ${IShellLink::GetPath} $0 '(.r3,${NSIS_MAX_STRLEN},0,0).r2'
          ${If} $2 = 0
          ${AndIf} $3 == "$INSTDIR\${EXE}"
            Delete "${LINK}"
          ${EndIf}
        ${EndIf}
        ${IUnknown::Release} $1 ""
      ${EndIf}
      ${IUnknown::Release} $0 ""
    ${EndIf}
  ${EndIf}
!macroend

!macro InstallShortcut LINK OLDLINK EXE ICON
  ${IfNot} ${FileExists} "${LINK}"
    CreateShortCut "${LINK}" "$INSTDIR\${EXE}" "" "$INSTDIR\${ICON}" 0
    ${If} ${FileExists} "${LINK}"
      !insertmacro RemoveOwnedShortcut "${OLDLINK}" "${EXE}"
    ${EndIf}
  ${EndIf}
!macroend

!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}"
!define FIREWALL_RULE "TailConnect"
!define FIREWALL_DELETE '"$SYSDIR\netsh.exe" advfirewall firewall delete rule name=all dir=in program="$INSTDIR\tailassist-desktop.exe"'
!define FIREWALL_ADD '"$SYSDIR\netsh.exe" advfirewall firewall add rule name="${FIREWALL_RULE}" dir=in action=allow program="$INSTDIR\tailassist-desktop.exe" enable=yes'

; An inbound Block rule, which Windows adds when its own firewall prompt is dismissed, overrides Allow rules, so clear this app's rules first.
Function AllowThroughFirewall
  ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "FirewallProgram"
  ${If} $0 == "$INSTDIR\tailassist-desktop.exe"
    Return
  ${EndIf}
  MessageBox MB_YESNO|MB_ICONQUESTION "Allow ${APP_NAME} through Windows Firewall?$\r$\n$\r$\nOther people need this to see your screen and hear you reliably. Windows will ask you to approve the change. On public networks, only nearby devices and your Tailscale devices are allowed." /SD IDNO IDYES allow_firewall
  Return
  allow_firewall:
  ClearErrors
  ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /s /c "${FIREWALL_DELETE} & ${FIREWALL_ADD} profile=private,domain && ${FIREWALL_ADD} profile=public remoteip=localsubnet,100.64.0.0/10,fd7a:115c:a1e0::/48"' SW_HIDE
  ${If} ${Errors}
    DetailPrint "The firewall was not changed. Windows may ask about ${APP_NAME} when it first connects."
    ClearErrors
    Return
  ${EndIf}
  WriteRegStr HKCU "${UNINSTALL_KEY}" "FirewallProgram" "$INSTDIR\tailassist-desktop.exe"
FunctionEnd

Function un.RemoveFirewallRules
  ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "FirewallProgram"
  ${If} $0 == "$INSTDIR\tailassist-desktop.exe"
  ${AndIfNot} ${Silent}
    ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /s /c "${FIREWALL_DELETE}"' SW_HIDE
    ClearErrors
  ${EndIf}
FunctionEnd

Section "Install"
  SetOutPath "$INSTDIR"
  File "${STAGE_DIR}\tailassist-desktop.exe"
  File "${STAGE_DIR}\tailassist-agent.exe"
  File "${STAGE_DIR}\tailassist-updater.exe"
  File "${STAGE_DIR}\tailassist-windows-service.exe"
  File /nonfatal "${STAGE_DIR}\tailassist-win-capture.exe"
  File "${STAGE_DIR}\Install-RemoteUnlock.ps1"
  File "${STAGE_DIR}\Install-VirtualDisplay.ps1"
  File "${STAGE_DIR}\tailassist-desktop.exe.manifest"
  File /nonfatal "${STAGE_DIR}\ffmpeg.exe"
  File "${STAGE_DIR}\tailassist.ico"
  File "${STAGE_DIR}\LICENSE"
  File "${STAGE_DIR}\README.md"

  ${If} $UsageStatsAsked == "1"
    Call ResolveStatsDataDir
    CreateDirectory "$StatsDataDir"
    ClearErrors
    FileOpen $0 "$StatsDataDir\telemetry-choice" w
    ${IfNot} ${Errors}
      FileWrite $0 "$UsageStatsChoice"
      FileClose $0
    ${EndIf}
  ${EndIf}

  WriteUninstaller "$INSTDIR\Uninstall.exe"
  CreateDirectory "$SMPROGRAMS\${APP_NAME}"
  !insertmacro InstallShortcut "$SMPROGRAMS\${APP_NAME}\${APP_NAME}.lnk" "$SMPROGRAMS\${APP_DIR}\${APP_DIR}.lnk" "tailassist-desktop.exe" "tailassist.ico"
  !insertmacro InstallShortcut "$SMPROGRAMS\${APP_NAME}\Uninstall ${APP_NAME}.lnk" "$SMPROGRAMS\${APP_DIR}\Uninstall ${APP_DIR}.lnk" "Uninstall.exe" "Uninstall.exe"
  !insertmacro InstallShortcut "$DESKTOP\${APP_NAME}.lnk" "$DESKTOP\${APP_DIR}.lnk" "tailassist-desktop.exe" "tailassist.ico"
  RMDir "$SMPROGRAMS\${APP_DIR}"

  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "DisplayName" "${APP_NAME}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "Publisher" "Yuktiv"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "DisplayVersion" "${APP_VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "DisplayIcon" "$INSTDIR\tailassist.ico"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "NoRepair" 1
  Call AllowThroughFirewall
SectionEnd

Function un.RemoveRemoteUnlock
  StrCpy $R0 ""
  ClearErrors
  ReadRegStr $R1 HKLM "SYSTEM\CurrentControlSet\Services\TailAssistRemoteUnlock" "ImagePath"
  ${IfNot} ${Errors}
    StrCpy $R0 "1"
  ${EndIf}
  SetShellVarContext all
  ${If} ${FileExists} "$APPDATA\${APP_DIR}\RemoteUnlock\sas-policy.json"
    StrCpy $R0 "1"
  ${EndIf}
  SetShellVarContext current
  ${If} $R0 == ""
    Return
  ${EndIf}
  StrCpy $R2 "$PROGRAMFILES64\${APP_DIR}\Install-RemoteUnlock.ps1"
  ${IfNot} ${FileExists} $R2
    StrCpy $R2 "$INSTDIR\Install-RemoteUnlock.ps1"
  ${EndIf}
  ${IfNot} ${FileExists} $R2
    StrCpy $R3 "missing script"
  ${Else}
    DetailPrint "Removing remote unlock (needs administrator approval)..."
    ; Disable Windows WOW64 32-bit filesystem redirection so 64-bit PowerShell updates the 64-bit registry view.
    ${DisableX64FSRedirection}
    nsExec::ExecToLog '"$SYSDIR\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -ExecutionPolicy Bypass -File "$R2" -Uninstall'
    Pop $R3
    ${EnableX64FSRedirection}
  ${EndIf}
  ${If} $R3 != "0"
    DetailPrint "Remote unlock was not removed ($R3)."
    MessageBox MB_OK|MB_ICONEXCLAMATION "Remote unlock, the ${APP_NAME} Windows service, was not removed. To remove it and restore the Ctrl+Alt+Del policy, run Install-RemoteUnlock.ps1 -Uninstall from $PROGRAMFILES64\${APP_DIR} in PowerShell as administrator." /SD IDOK
  ${EndIf}
FunctionEnd

Section "Uninstall"
  Call un.RemoveRemoteUnlock
  Call un.RemoveFirewallRules
  !insertmacro RemoveOwnedShortcut "$DESKTOP\${APP_NAME}.lnk" "tailassist-desktop.exe"
  !insertmacro RemoveOwnedShortcut "$SMPROGRAMS\${APP_NAME}\${APP_NAME}.lnk" "tailassist-desktop.exe"
  !insertmacro RemoveOwnedShortcut "$SMPROGRAMS\${APP_NAME}\Uninstall ${APP_NAME}.lnk" "Uninstall.exe"
  RMDir "$SMPROGRAMS\${APP_NAME}"
  Delete "$INSTDIR\tailassist-desktop.exe"
  Delete "$INSTDIR\tailassist-agent.exe"
  Delete "$INSTDIR\tailassist-updater.exe"
  Delete "$INSTDIR\tailassist-windows-service.exe"
  Delete "$INSTDIR\tailassist-win-capture.exe"
  Delete "$INSTDIR\Install-RemoteUnlock.ps1"
  Delete "$INSTDIR\Install-VirtualDisplay.ps1"
  Delete "$INSTDIR\tailassist-desktop.exe.manifest"
  Delete "$INSTDIR\ffmpeg.exe"
  Delete "$INSTDIR\tailassist.ico"
  Delete "$INSTDIR\LICENSE"
  Delete "$INSTDIR\README.md"
  Delete "$INSTDIR\.tailassist-update-lock"
  Delete "$INSTDIR\.tailassist-update-status.json"
  ClearErrors
  FindFirst $0 $1 "$INSTDIR\.tailassist-update-*"
  loop_update_cleanup:
    IfErrors done_update_cleanup
    StrCmp $1 "" done_update_cleanup
    IfFileExists "$INSTDIR\$1\*.*" is_update_dir is_update_file
  is_update_dir:
    RMDir /r "$INSTDIR\$1"
    Goto next_update_cleanup
  is_update_file:
    Delete "$INSTDIR\$1"
  next_update_cleanup:
    ClearErrors
    FindNext $0 $1
    Goto loop_update_cleanup
  done_update_cleanup:
  FindClose $0
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}"
SectionEnd
