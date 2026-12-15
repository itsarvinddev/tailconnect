; TailConnect NSIS Installer (Per-User, Zero-UAC, GPL-3.0-only)
!define APP_NAME "TailConnect"
; Existing installs, the protected service and updater share these paths.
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
!include "Win\COM.nsh"
!include "x64.nsh"

Name "${APP_NAME} ${APP_VERSION}"
OutFile "${OUT_FILE}"
InstallDir "$LOCALAPPDATA\${APP_DIR}"
InstallDirRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "InstallLocation"
RequestExecutionLevel user
Icon "${STAGE_DIR}\tailassist.ico"
UninstallIcon "${STAGE_DIR}\tailassist.ico"

; NSIS creates the uninstaller before embedding it in Setup. Require the
; signing and verification subprocess to succeed before it can be embedded.
!ifdef TAILCONNECT_SIGN_SCRIPT
  !uninstfinalize 'powershell.exe -NoProfile -NonInteractive -File "${TAILCONNECT_SIGN_SCRIPT}" -Uninstaller "%1"' = 0
!endif

Page directory
Page instfiles
UninstPage uninstConfirm
UninstPage instfiles

; Start Menu folders can contain user files. Only remove links pointing at our
; own executable in this installation. Ignore unreadable or repointed links.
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
SectionEnd

; Remote unlock is a machine-wide LocalSystem service, set up separately with
; administrator approval, that can also change the Ctrl+Alt+Del policy
; (SoftwareSASGeneration). Its own script removes it and puts the policy back;
; the script asks Windows for that approval. Runs before the script is deleted.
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
  ; Prefer the administrator-protected copy that set the service up.
  StrCpy $R2 "$PROGRAMFILES64\${APP_DIR}\Install-RemoteUnlock.ps1"
  ${IfNot} ${FileExists} $R2
    StrCpy $R2 "$INSTDIR\Install-RemoteUnlock.ps1"
  ${EndIf}
  ${IfNot} ${FileExists} $R2
    StrCpy $R3 "missing script"
  ${Else}
    DetailPrint "Removing remote unlock (needs administrator approval)..."
    ; 64-bit PowerShell, so the policy is written outside the 32-bit registry view.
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
