; PC Remote installer. Per-user install: no administrator rights, no UAC.
Unicode true
Name "PC Remote"
OutFile "PCRemote-Setup.exe"
RequestExecutionLevel user
InstallDir "$APPDATA\PCRemote"
SetCompressor /SOLID lzma
BrandingText "PC Remote"
Icon "assets\idle.ico"
UninstallIcon "assets\idle.ico"

!include "MUI2.nsh"
!define MUI_ICON "assets\idle.ico"
!define MUI_UNICON "assets\idle.ico"
!define MUI_FINISHPAGE_RUN "$INSTDIR\PCRemote.exe"
!define MUI_FINISHPAGE_RUN_TEXT "Запустить PC Remote (покажет код доступа)"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "Russian"

!define RUNKEY "Software\Microsoft\Windows\CurrentVersion\Run"
!define UNINSTKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\PCRemote"

Section "Install"
  ; A running copy would block overwriting the file — stop it first.
  nsExec::Exec 'taskkill /IM PCRemote.exe /F'
  Sleep 500
  SetOutPath "$INSTDIR"
  File "PCRemote.exe"

  ; Autostart from the stable install path (survives cleaning Downloads).
  WriteRegStr HKCU "${RUNKEY}" "PCRemote" '"$INSTDIR\PCRemote.exe" -quiet'

  ; Shortcuts.
  CreateDirectory "$SMPROGRAMS\PC Remote"
  CreateShortcut "$SMPROGRAMS\PC Remote\PC Remote.lnk" "$INSTDIR\PCRemote.exe"
  CreateShortcut "$SMPROGRAMS\PC Remote\Удалить PC Remote.lnk" "$INSTDIR\Uninstall.exe"

  ; Add/Remove Programs entry.
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  WriteRegStr   HKCU "${UNINSTKEY}" "DisplayName"     "PC Remote"
  WriteRegStr   HKCU "${UNINSTKEY}" "DisplayIcon"     "$INSTDIR\PCRemote.exe"
  WriteRegStr   HKCU "${UNINSTKEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr   HKCU "${UNINSTKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr   HKCU "${UNINSTKEY}" "Publisher"       "PC Remote"
  WriteRegDWORD HKCU "${UNINSTKEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTKEY}" "NoRepair" 1
SectionEnd

Section "Uninstall"
  nsExec::Exec 'taskkill /IM PCRemote.exe /F'
  Sleep 500
  DeleteRegValue HKCU "${RUNKEY}" "PCRemote"
  DeleteRegKey   HKCU "${UNINSTKEY}"
  ; also remove the scheduled task that parental mode may have created
  nsExec::Exec 'schtasks /Delete /TN PCRemote /F'
  Delete "$SMPROGRAMS\PC Remote\PC Remote.lnk"
  Delete "$SMPROGRAMS\PC Remote\Удалить PC Remote.lnk"
  RMDir  "$SMPROGRAMS\PC Remote"
  Delete "$INSTDIR\PCRemote.exe"
  Delete "$INSTDIR\Uninstall.exe"
  Delete "$INSTDIR\config.json"
  Delete "$INSTDIR\log.txt"
  Delete "$INSTDIR\code.html"
  RMDir  "$INSTDIR"
SectionEnd
