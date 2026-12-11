import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { readFileSync } from "node:fs";
import Module, { createRequire } from "node:module";
import { resolve } from "node:path";
import { test } from "node:test";

const desktop = resolve(import.meta.dirname, "..");
const require = createRequire(import.meta.url);
const build = JSON.parse(readFileSync(resolve(desktop, "package.json"), "utf8")).build;

// main.cjs loaded under stand-ins for electron, electron-updater and
// electron-log (CI runs these tests without desktop/node_modules). The app
// never becomes ready, so nothing starts: only what main.cjs does as it
// loads (its event handlers and logger setup) is there to look at.
function secfixShellLoadMain() {
  const preloads = [];
  const defaultSession = {
    registerPreloadScript(script) {
      preloads.push(script);
    },
    setPreloads(list) {
      preloads.push(...list);
    },
    setPermissionRequestHandler() {},
    setPermissionCheckHandler() {},
  };
  const app = Object.assign(new EventEmitter(), {
    isPackaged: false,
    requestSingleInstanceLock: () => true,
    whenReady: () => new Promise(() => {}),
    quit() {},
    getVersion: () => "0.0.0",
  });
  const electron = {
    app,
    BrowserWindow: class {},
    dialog: {},
    Menu: {},
    session: { defaultSession },
    shell: {},
  };
  // electron-log 5: initialize() registers a frame preload on every session
  // unless it is given preload: false. That preload puts window.__electronLog
  // in every page, an IPC channel into the main process that writes main.log
  // lines and opens native error dialogs with text the page picks.
  const log = {
    transports: { console: {}, file: {}, ipc: { level: "silly" } },
    initialize({ preload = true } = {}) {
      if (preload) defaultSession.registerPreloadScript({ id: "electron-log-preload", type: "frame" });
    },
    debug() {},
    info() {},
    warn() {},
    error() {},
  };
  const fakes = { electron, "electron-updater": { autoUpdater: {} }, "electron-log": log };
  const mainPath = resolve(desktop, "main.cjs");
  const load = Module._load;
  Module._load = function secfixShellLoad(request, parent, isMain) {
    if (Object.hasOwn(fakes, request)) return fakes[request];
    return load.call(this, request, parent, isMain);
  };
  try {
    delete require.cache[mainPath];
    require(mainPath);
  } finally {
    Module._load = load;
  }
  return { app, log, preloads };
}

// What Electron sends once select-client-certificate has been emitted: the
// first certificate in the OS store unless a listener called
// preventDefault, otherwise what the listener passed to the callback.
function secfixShellAnswerCertificateRequest(app, hostAndPort, list) {
  let prevented = false;
  const event = {
    preventDefault() {
      prevented = true;
    },
  };
  let answered = false;
  let chosen;
  app.emit("select-client-certificate", event, null, hostAndPort, list, (certificate) => {
    answered = true;
    chosen = certificate;
  });
  if (!prevented) return list[0];
  assert.ok(answered, "the handshake is left waiting instead of going on without a certificate");
  return chosen;
}

// A markdown image on any https host makes the window open a TLS connection
// to it. If that server asks for a client certificate and the app does not
// answer, Electron sends the first one in the OS store without asking:
// a work or smart-card certificate names the user and their organisation.
test("the desktop window never sends a client certificate to a server that asks for one", () => {
  const { app } = secfixShellLoadMain();
  const certificate = {
    subjectName: "alice@corp.example",
    issuerName: "Corp Device CA",
    data: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n",
  };
  for (const host of ["cert-harvest.example:443", "hub.example.com:443", "127.0.0.1:5666"]) {
    assert.equal(
      secfixShellAnswerCertificateRequest(app, host, [certificate]),
      undefined,
      `${host} gets the user's client certificate`,
    );
  }
});

// The window has no preload of its own and runs sandboxed, so a page,
// a remote hub's included, has no way into the main process. A preload from
// the logging library would be one.
test("pages in the desktop window get no channel into the main process", () => {
  const { log, preloads } = secfixShellLoadMain();
  assert.deepEqual(preloads, [], "a preload gives every page window.__electronLog, which writes main.log and opens error dialogs");
  assert.equal(log.transports.ipc.level, false, "main-process log lines are sent to the pages in the window");
});

function secfixShellNsisMacro(name) {
  const script = readFileSync(resolve(desktop, build.nsis.include), "utf8");
  return new RegExp(`!macro ${name}\\b([\\s\\S]*?)!macroend`).exec(script)?.[1] ?? "";
}

// electron-builder runs customInstall only once every file is in place.
// Until then each file has the ACL of a folder other users may write: one
// of them can replace Nodevas.exe, keep a handle open to write it after the
// lock, or leave a DLL of their own, and the lock then protects their copy.
// So the folder is settled in customUnInstallCheck, the last hook before
// SetOutPath $INSTDIR: after the old version is uninstalled, before the
// first file is written. (customInit is too early: the install-mode page
// and its elevated second instance set $INSTDIR again after it.)
test("the Windows installer puts an all-users install in Program Files before it writes a file", () => {
  const check = secfixShellNsisMacro("customUnInstallCheck");
  assert.notEqual(check, "", "nothing moves an install before its files are written");
  const all = /\$\{if\} \$installMode == "all"([\s\S]*?)\$\{elseif\}/.exec(check)?.[1] ?? "";
  assert.match(all, /StrCpy \$0 "\$PROGRAMFILES64"/, "the 64-bit Program Files is where an all-users install goes");
  assert.match(all, /\$\{RunningX64\}/, "Program Files is picked as the template picks it");
  assert.match(all, /StrCpy \$0 "\$0\\\$\{APP_FILENAME\}"/, "the install gets its own folder in Program Files");
  assert.match(all, /"\$PROGRAMFILES\\"/, "an install in Program Files stays where it is");
  assert.match(all, /"\$PROGRAMFILES64\\"/, "an install in the 64-bit Program Files stays where it is");
  assert.match(check, /StrCpy \$INSTDIR "\$0"/, "an install anywhere else is moved");
  assert.match(check, /StrCpy \$appExe "\$INSTDIR\\\$\{APP_EXECUTABLE_FILENAME\}"/, "the app is started, and registered, from the new folder");
  assert.doesNotMatch(check, /icacls|CreateDirectory|SetOutPath/, "nothing is written into the old folder");
});

// A just-me install outside the user's own Programs folder is open the same
// way, to every account that may write where it sits.
test("the Windows installer puts a just-me install in the user's Programs folder before it writes a file", () => {
  const check = secfixShellNsisMacro("customUnInstallCheck");
  const mine = /\$\{elseif\} \$installMode == "CurrentUser"([\s\S]*?)\$\{endif\}/.exec(check)?.[1] ?? "";
  assert.match(mine, /StrCpy \$0 "\$LOCALAPPDATA\\Programs\\\$\{APP_FILENAME\}"/, "a just-me install goes to the user's Programs folder");
  assert.match(mine, /"\$LOCALAPPDATA\\Programs\\"/, "an install there stays where it is");
});

// "C:\Program Files\..\Nodevas" starts like Program Files but is C:\Nodevas.
test("the Windows installer does not take a path with .. for one inside Program Files", () => {
  const check = secfixShellNsisMacro("customUnInstallCheck");
  assert.match(check, /StrCpy \$2 "\$INSTDIR" 2 \$1/, "the path is read two characters at a time");
  assert.match(check, /\$\{if\} \$2 == "\.\."\s+StrCpy \$nodevasMovedFrom "\$INSTDIR"/, "a path with .. is moved");
});

// Defining customUnInstallCheck replaces the template's own check of the old
// version's uninstall: an uninstaller that failed must still stop the
// install rather than install over what it left.
test("the Windows installer still stops when the old version's uninstaller fails", () => {
  const check = secfixShellNsisMacro("customUnInstallCheck");
  const ordered = /\$\{if\} \$\{Errors\}[\s\S]*?\$\{elseif\} \$R0 != 0[\s\S]*?\$\(uninstallFailed\)[\s\S]*?SetErrorLevel 2\s+Quit/;
  assert.match(check, ordered, "the template's check of the old uninstall is gone");
  assert.ok(check.indexOf("${Errors}") < check.indexOf("Push $0"), "the error flag is read before anything can change it");
});

// Upgrades keep the old Start menu and desktop shortcuts, which point into
// the folder the old uninstaller has just removed: anyone may then put a
// Nodevas.exe there for them to open.
test("the Windows installer points kept shortcuts at the folder it moved to", () => {
  const install = secfixShellNsisMacro("customInstall");
  const moved = /\$\{if\} \$nodevasMovedFrom != ""([\s\S]*?)\n {2}\$\{endif\}/.exec(install)?.[1] ?? "";
  assert.match(moved, /CreateShortCut "\$newStartMenuLink" "\$appExe"/, "the Start menu shortcut still opens the old folder");
  assert.match(moved, /CreateShortCut "\$newDesktopLink" "\$appExe"/, "the desktop shortcut still opens the old folder");
});

// The script is only compiled by the Windows release build, so a block left
// open there fails no earlier check: every macro, !ifdef, ${if} and ${Do}
// in it is closed, in order.
test("the installer script closes every block it opens", () => {
  const script = readFileSync(resolve(desktop, build.nsis.include), "utf8");
  const closers = { "!macro": ["!macroend"], "!if": ["!endif"], "${if}": ["${endif}"], "${do}": ["${loop}", "${loopuntil}", "${loopwhile}"] };
  const middles = { "!if": ["!else"], "${if}": ["${elseif}", "${else}", "${orif}", "${andif}"] };
  const stack = [];
  for (const [index, raw] of script.split("\n").entries()) {
    const word = raw.trim().split(/\s+/)[0].toLowerCase();
    const where = `line ${index + 1}: ${raw.trim()}`;
    if (word === "" || word.startsWith(";")) continue;
    const opener = word === "!ifdef" || word === "!ifndef" ? "!if" : word;
    if (closers[opener]) {
      stack.push(opener);
    } else if (Object.values(closers).some((ends) => ends.includes(word))) {
      const top = stack.pop();
      assert.ok(top && closers[top].includes(word), `${where} closes ${top ?? "nothing"}`);
    } else if (Object.values(middles).some((words) => words.includes(word))) {
      const top = stack.at(-1);
      assert.ok(top && middles[top]?.includes(word), `${where} is not inside a block it belongs to`);
    }
  }
  assert.deepEqual(stack, [], "a block is left open");
});

// makensis runs with -WX, and a variable the uninstaller build declares but
// never uses is a warning: the release build would fail.
test("the installer script declares its variable for the installer build only", () => {
  const script = readFileSync(resolve(desktop, build.nsis.include), "utf8");
  assert.match(script, /!ifndef BUILD_UNINSTALLER\s+(?:;[^\n]*\n\s*)*Var nodevasMovedFrom\s+!endif/, "the variable is declared for the uninstaller too");
});
