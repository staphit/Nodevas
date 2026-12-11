; Included by electron-builder's NSIS template (package.json build.nsis.include).
;
; An all-users install outside Program Files keeps the ACL of the folder it
; sits in. On a drive root or a data drive that lets every signed-in user
; replace Nodevas.exe, resources\bin\nodevas.exe or postgres.exe, which run
; as whoever opens Nodevas next, or the uninstaller, which the next upgrade
; runs as administrator. Installs made with the old folder page are like
; that, as are /D= installs, and every upgrade installs into the same folder
; again (the template reads InstallLocation back). A just-me install outside
; the user's own Programs folder (the default, %LOCALAPPDATA%\Programs) is
; open the same way, and its upgrades run as that user.
;
; Locking such a folder once the files are in place is too late: while they
; are written another user may replace one, keep a handle open to write it
; after the lock, or leave a DLL of their own, and the lock then guards
; their copy. Nor does a locked folder help when a folder above it may be
; renamed and put back with other files. So customUnInstallCheck, the last
; hook the template runs before it writes a file (after the old version is
; uninstalled, before SetOutPath $INSTDIR), moves such an install to the
; folder it belongs in: Program Files for all users, the user's Programs
; folder for just me. customInstall then points kept shortcuts there, and
; still locks a folder outside those two, in case an electron-builder
; release stops calling that hook: Program Files' rules for all users
; (SYSTEM and administrators change it, users and app containers only read
; and run it), the user profile's for just me (SYSTEM, administrators and
; that user change it, nobody else even reads it).

!ifndef BUILD_UNINSTALLER
  ; The folder an install was moved out of, or empty. Declared for the
  ; installer only: makensis runs with -WX, and in the uninstaller build an
  ; unused variable is a warning.
  Var nodevasMovedFrom
!endif

!macro customUnInstallCheck
  ; Defining this macro replaces the template's own check of the old
  ; version's uninstall (handleUninstallResult), so it comes first, as the
  ; template has it: an uninstaller that could not start is noted, one that
  ; failed stops the install.
  ${if} ${Errors}
    DetailPrint `Uninstall was not successful. Not able to launch uninstaller!`
  ${elseif} $R0 != 0
    MessageBox MB_OK|MB_ICONEXCLAMATION "$(uninstallFailed): $R0"
    DetailPrint `Uninstall was not successful. Uninstaller error code: $R0.`
    SetErrorLevel 2
    Quit
  ${endif}

  Push $0
  Push $1
  Push $2
  ; $0 is the folder this kind of install belongs in.
  StrCpy $0 ""
  StrCpy $nodevasMovedFrom ""
  ${if} $installMode == "all"
    ; Program Files, picked as the template picks it for a first install.
    StrCpy $0 "$PROGRAMFILES"
    !ifdef APP_64
      ${if} ${RunningX64}
        StrCpy $0 "$PROGRAMFILES64"
      ${endif}
    !endif
    !ifdef MENU_FILENAME
      StrCpy $0 "$0\${MENU_FILENAME}"
    !endif
    StrCpy $0 "$0\${APP_FILENAME}"
    StrCpy $nodevasMovedFrom "$INSTDIR"
    StrLen $1 "$PROGRAMFILES\"
    StrCpy $2 "$INSTDIR" $1
    ${if} $2 == "$PROGRAMFILES\"
      StrCpy $nodevasMovedFrom ""
    ${endif}
    StrLen $1 "$PROGRAMFILES64\"
    StrCpy $2 "$INSTDIR" $1
    ${if} $2 == "$PROGRAMFILES64\"
      StrCpy $nodevasMovedFrom ""
    ${endif}
  ${elseif} $installMode == "CurrentUser"
    StrCpy $0 "$LOCALAPPDATA\Programs\${APP_FILENAME}"
    StrCpy $nodevasMovedFrom "$INSTDIR"
    StrLen $1 "$LOCALAPPDATA\Programs\"
    StrCpy $2 "$INSTDIR" $1
    ${if} $2 == "$LOCALAPPDATA\Programs\"
      StrCpy $nodevasMovedFrom ""
    ${endif}
  ${endif}
  ; "C:\Program Files\..\Nodevas" starts like Program Files but is C:\Nodevas:
  ; a path with .. in it is moved too.
  ${if} $0 != ""
    StrCpy $1 0
    ${Do}
      StrCpy $2 "$INSTDIR" 2 $1
      ${if} $2 == ".."
        StrCpy $nodevasMovedFrom "$INSTDIR"
        StrCpy $2 ""
      ${else}
        IntOp $1 $1 + 1
      ${endif}
    ${LoopUntil} $2 == ""
  ${endif}
  ${if} $nodevasMovedFrom != ""
    DetailPrint "Installing into $0: other accounts may be able to change $nodevasMovedFrom"
    StrCpy $INSTDIR "$0"
    StrCpy $appExe "$INSTDIR\${APP_EXECUTABLE_FILENAME}"
  ${endif}
  Pop $2
  Pop $1
  Pop $0
!macroend

!macro customInstall
  ; Upgrades keep the Start menu and desktop shortcuts, which for a moved
  ; install still open the old folder. The old uninstaller has just removed
  ; it, and anyone who may write where it was could put a Nodevas.exe there
  ; for them to open, so they open the new folder instead.
  ${if} $nodevasMovedFrom != ""
    ${if} ${FileExists} "$newStartMenuLink"
      CreateShortCut "$newStartMenuLink" "$appExe" "" "$appExe" 0 "" "" "${APP_DESCRIPTION}"
      ClearErrors
      WinShell::SetLnkAUMI "$newStartMenuLink" "${APP_ID}"
    ${endif}
    ${if} ${FileExists} "$newDesktopLink"
      CreateShortCut "$newDesktopLink" "$appExe" "" "$appExe" 0 "" "" "${APP_DESCRIPTION}"
      ClearErrors
      WinShell::SetLnkAUMI "$newDesktopLink" "${APP_ID}"
    ${endif}
  ${endif}
  ${if} $installMode == "all"
    Push $0
    Push $1
    Push $2
    StrCpy $0 "lock"
    StrLen $1 "$PROGRAMFILES\"
    StrCpy $2 "$INSTDIR" $1
    ${if} $2 == "$PROGRAMFILES\"
      StrCpy $0 "keep"
    ${endif}
    StrLen $1 "$PROGRAMFILES64\"
    StrCpy $2 "$INSTDIR" $1
    ${if} $2 == "$PROGRAMFILES64\"
      StrCpy $0 "keep"
    ${endif}
    ${if} $0 == "lock"
      DetailPrint "Only administrators may change $INSTDIR"
      ; Administrators own every file, so a file someone else left here no
      ; longer lets them change its ACL.
      nsExec::ExecToLog '"$SYSDIR\icacls.exe" "$INSTDIR" /setowner *S-1-5-32-544 /T /C /Q'
      Pop $1
      ; Every file and folder drops ACEs of its own and inherits again...
      nsExec::ExecToLog '"$SYSDIR\icacls.exe" "$INSTDIR" /reset /T /C /Q'
      Pop $1
      ; ...from the install folder alone, which stops inheriting from its
      ; parent and grants what Program Files grants.
      nsExec::ExecToLog '"$SYSDIR\icacls.exe" "$INSTDIR" /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F *S-1-5-32-545:(OI)(CI)RX *S-1-15-2-1:(OI)(CI)RX *S-1-15-2-2:(OI)(CI)RX /Q'
      Pop $1
      ${if} $1 != 0
        DetailPrint "icacls could not restrict $INSTDIR (exit code $1)"
      ${endif}
    ${endif}
    Pop $2
    Pop $1
    Pop $0
  ${elseif} $installMode == "CurrentUser"
    Push $0
    Push $1
    Push $2
    Push $3
    Push $4
    StrCpy $0 "lock"
    StrLen $1 "$LOCALAPPDATA\Programs\"
    StrCpy $2 "$INSTDIR" $1
    ${if} $2 == "$LOCALAPPDATA\Programs\"
      StrCpy $0 "keep"
    ${endif}
    ${if} $0 == "lock"
      ; This account's SID, from the line whoami prints:
      ; "domain\name","S-1-5-21-..." (S-1-12-1-... for an Entra ID account).
      StrCpy $3 ""
      nsExec::ExecToStack '"$SYSDIR\whoami.exe" /user /fo csv /nh'
      Pop $1
      Pop $2
      ${if} $1 == 0
        StrCpy $1 0
        ${Do}
          StrCpy $4 $2 6 $1
          ${if} $4 == ',"S-1-'
            IntOp $1 $1 + 2
            StrCpy $3 $2 "" $1
            StrCpy $4 ""
          ${endif}
          IntOp $1 $1 + 1
        ${LoopUntil} $4 == ""
        ; Up to the closing quote: nothing that could end the argument.
        StrCpy $1 0
        ${Do}
          StrCpy $4 $3 1 $1
          ${if} $4 == '"'
          ${OrIf} $4 == " "
          ${OrIf} $4 == ","
          ${OrIf} $4 == "$\r"
          ${OrIf} $4 == "$\n"
            StrCpy $4 ""
          ${else}
            IntOp $1 $1 + 1
          ${endif}
        ${LoopUntil} $4 == ""
        StrCpy $3 $3 $1
      ${endif}
      StrLen $1 $3
      ${if} $1 < 8
        ; Without the SID the user could be locked out of their own
        ; install, and updates with them: the folder stays as it is.
        DetailPrint "Could not tell this account's SID; $INSTDIR keeps its permissions"
      ${else}
        DetailPrint "Only you and administrators may change $INSTDIR"
        ; Every file and folder drops ACEs of its own and inherits again...
        nsExec::ExecToLog '"$SYSDIR\icacls.exe" "$INSTDIR" /reset /T /C /Q'
        Pop $1
        ; ...from the install folder alone, which stops inheriting from its
        ; parent and grants what the user's own profile grants: SYSTEM,
        ; administrators and this account. Files another account made here
        ; keep their owner, who may still change them; an administrator's
        ; all-users install has no such gap.
        nsExec::ExecToLog '"$SYSDIR\icacls.exe" "$INSTDIR" /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F *$3:(OI)(CI)F /Q'
        Pop $1
        ${if} $1 != 0
          DetailPrint "icacls could not restrict $INSTDIR (exit code $1)"
        ${endif}
      ${endif}
    ${endif}
    Pop $4
    Pop $3
    Pop $2
    Pop $1
    Pop $0
  ${endif}
!macroend
