; TailAssist NSIS Installer (Per-User, Zero-UAC, Apache-2.0)
!define APP_NAME "TailAssist"
!define APP_ID "dev.itsarvind.tailassist"
!ifndef APP_VERSION
  !define APP_VERSION "0.1.0"
!endif
!ifndef STAGE_DIR
  !define STAGE_DIR "."
!endif
!ifndef OUT_FILE
  !define OUT_FILE "TailAssist-Setup.exe"
!endif

Name "${APP_NAME} ${APP_VERSION}"
OutFile "${OUT_FILE}"
InstallDir "$LOCALAPPDATA\${APP_NAME}"
RequestExecutionLevel user
Unicode True
Icon "${STAGE_DIR}\tailassist.ico"
UninstallIcon "${STAGE_DIR}\tailassist.ico"

Page directory
Page instfiles
UninstPage uninstConfirm
UninstPage instfiles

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

  CreateDirectory "$SMPROGRAMS\${APP_NAME}"
  CreateShortCut "$SMPROGRAMS\${APP_NAME}\${APP_NAME}.lnk" "$INSTDIR\tailassist-desktop.exe" "" "$INSTDIR\tailassist.ico" 0
  CreateShortCut "$SMPROGRAMS\${APP_NAME}\Uninstall ${APP_NAME}.lnk" "$INSTDIR\Uninstall.exe"
  CreateShortCut "$DESKTOP\${APP_NAME}.lnk" "$INSTDIR\tailassist-desktop.exe" "" "$INSTDIR\tailassist.ico" 0

  WriteUninstaller "$INSTDIR\Uninstall.exe"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "DisplayName" "${APP_NAME}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "DisplayVersion" "${APP_VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "DisplayIcon" "$INSTDIR\tailassist.ico"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_ID}" "NoRepair" 1
SectionEnd

Section "Uninstall"
  Delete "$DESKTOP\${APP_NAME}.lnk"
  RMDir /r "$SMPROGRAMS\${APP_NAME}"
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
