package execlaunch

import (
	"slices"
	"strings"
	"testing"
)

func TestParseWindowsCmdShimFormats(t *testing.T) {
	t.Parallel()

	t.Run("npm cmd-shim v7+", func(t *testing.T) {
		shim := `@ECHO off
GOTO start
:find_dp0
SET dp0=%~dp0
EXIT /b
:start
SETLOCAL
CALL :find_dp0
IF EXIST "%dp0%\node.exe" (
  SET "_prog=%dp0%\node.exe"
) ELSE (
  SET "_prog=node"
  SET PATHEXT=%PATHEXT:;.JS;=;%
)
endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\node_modules\@openai\codex\bin\codex.js" %*
`
		got, ok := ParseWindowsCmdShim(`C:\Users\R & D\AppData\Roaming\npm\codex.cmd`, []byte(shim))
		if !ok {
			t.Fatal("expected cmd-shim v7+ to parse")
		}
		if len(got.InterpreterTokens) != 1 || got.InterpreterTokens[0] != `C:\Users\R & D\AppData\Roaming\npm\node.exe` {
			t.Fatalf("InterpreterTokens = %#v", got.InterpreterTokens)
		}
		if got.FallbackInterpreter != "node" {
			t.Fatalf("FallbackInterpreter = %q, want node", got.FallbackInterpreter)
		}
		wantScript := `C:\Users\R & D\AppData\Roaming\npm\node_modules\@openai\codex\bin\codex.js`
		if !slices.Equal(got.FixedArgs, []string{wantScript}) || got.ScriptPath != wantScript {
			t.Fatalf("FixedArgs=%#v ScriptPath=%q", got.FixedArgs, got.ScriptPath)
		}
	})

	t.Run("old cmd-shim IF EXIST one-liner", func(t *testing.T) {
		shim := `@IF EXIST "%~dp0\node.exe" ("%~dp0\node.exe" --no-warnings "%~dp0\node_modules\@anthropic-ai\claude-code\cli.js" %*) ELSE (@SETLOCAL & @SET PATHEXT=%PATHEXT:;.JS;=;% & node --no-warnings "%~dp0\node_modules\@anthropic-ai\claude-code\cli.js" %*)`
		got, ok := ParseWindowsCmdShim(`C:\Users\张三\AppData\Roaming\npm\claude.cmd`, []byte(shim))
		if !ok {
			t.Fatal("expected old one-line cmd-shim to parse")
		}
		if got.InterpreterTokens[0] != `C:\Users\张三\AppData\Roaming\npm\node.exe` {
			t.Fatalf("InterpreterTokens = %#v", got.InterpreterTokens)
		}
		if !slices.Equal(got.FixedArgs, []string{"--no-warnings", `C:\Users\张三\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js`}) {
			t.Fatalf("FixedArgs = %#v", got.FixedArgs)
		}
	})

	t.Run("pnpm cmd-shim preserves NODE_PATH", func(t *testing.T) {
		shim := `@ECHO off
GOTO start
:find_dp0
SET dp0=%~dp0
EXIT /b
:start
SETLOCAL
CALL :find_dp0
SET "NODE_PATH=%dp0%\global\5\.pnpm\node_modules"
IF EXIST "%dp0%\node.exe" (
  SET "_prog=%dp0%\node.exe"
) ELSE (
  SET "_prog=node"
)
endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%" "%dp0%\global\5\node_modules\@openai\codex\bin\codex.js" %*
`
		got, ok := ParseWindowsCmdShim(`C:\Users\alice\AppData\Local\pnpm\codex.cmd`, []byte(shim))
		if !ok {
			t.Fatal("expected pnpm shim to parse")
		}
		if got.EnvOverrides["NODE_PATH"] != `C:\Users\alice\AppData\Local\pnpm\global\5\.pnpm\node_modules` {
			t.Fatalf("NODE_PATH = %q", got.EnvOverrides["NODE_PATH"])
		}
	})

	t.Run("electron CLI wrapper agy.cmd", func(t *testing.T) {
		shim := `@echo off
setlocal
set "ELECTRON_RUN_AS_NODE=1"
"%~dp0\..\Antigravity.exe" "%~dp0\..\resources\app\out\cli.js" %*
`
		got, ok := ParseWindowsCmdShim(`C:\Users\alice\AppData\Local\Programs\Antigravity\bin\agy.cmd`, []byte(shim))
		if !ok {
			t.Fatal("expected Electron CLI .cmd to parse")
		}
		if got.InterpreterTokens[0] != `C:\Users\alice\AppData\Local\Programs\Antigravity\Antigravity.exe` {
			t.Fatalf("exe = %q", got.InterpreterTokens[0])
		}
		if got.EnvOverrides["ELECTRON_RUN_AS_NODE"] != "1" {
			t.Fatalf("ELECTRON_RUN_AS_NODE = %q", got.EnvOverrides["ELECTRON_RUN_AS_NODE"])
		}
		if !strings.HasSuffix(got.ScriptPath, `resources\app\out\cli.js`) {
			t.Fatalf("ScriptPath = %q", got.ScriptPath)
		}
	})

	t.Run("scoop direct exe shim", func(t *testing.T) {
		shim := `@"C:\scoop\apps\codex\current\codex.exe" --flag %*`
		got, ok := ParseWindowsCmdShim(`C:\scoop\shims\codex.cmd`, []byte(shim))
		if !ok {
			t.Fatal("expected Scoop .cmd shim to parse")
		}
		if got.InterpreterTokens[0] != `C:\scoop\apps\codex\current\codex.exe` {
			t.Fatalf("exe = %q", got.InterpreterTokens[0])
		}
		if !slices.Equal(got.FixedArgs, []string{"--flag"}) {
			t.Fatalf("FixedArgs = %#v", got.FixedArgs)
		}
	})

	t.Run("official npm.cmd with FOR /F unwraps cleanly", func(t *testing.T) {
		shim := `:: Created by npm, please don't edit manually.
@ECHO OFF
SETLOCAL
SET "NODE_EXE=%~dp0\node.exe"
IF NOT EXIST "%NODE_EXE%" (
  SET "NODE_EXE=node"
)
SET "NPM_PREFIX_JS=%~dp0\node_modules\npm\bin\npm-prefix.js"
SET "NPM_CLI_JS=%~dp0\node_modules\npm\bin\npm-cli.js"
FOR /F "delims=" %%F IN ('CALL "%NODE_EXE%" "%NPM_PREFIX_JS%"') DO (
  SET "NPM_PREFIX_NPM_CLI_JS=%%F\node_modules\npm\bin\npm-cli.js"
)
IF EXIST "%NPM_PREFIX_NPM_CLI_JS%" (
  SET "NPM_CLI_JS=%NPM_PREFIX_NPM_CLI_JS%"
)
"%NODE_EXE%" "%NPM_CLI_JS%" %*
`
		got, ok := ParseWindowsCmdShim(`C:\Program Files\nodejs\npm.cmd`, []byte(shim))
		if !ok {
			t.Fatal("expected official npm.cmd with FOR /F to parse")
		}
		if got.InterpreterTokens[0] != `C:\Program Files\nodejs\node.exe` || got.FallbackInterpreter != "node" {
			t.Fatalf("Interpreter=%#v fallback=%q", got.InterpreterTokens, got.FallbackInterpreter)
		}
		if got.ScriptPath != `C:\Program Files\nodejs\node_modules\npm\bin\npm-cli.js` {
			t.Fatalf("ScriptPath = %q", got.ScriptPath)
		}
	})

	t.Run("complex dynamic batch returns ok=false", func(t *testing.T) {
		shim := "@echo off\r\nfor /f %%i in ('where foo') do set FOO=%%i\r\n\"%FOO%\" %*\r\n"
		if _, ok := ParseWindowsCmdShim(`C:\custom\wrapper.cmd`, []byte(shim)); ok {
			t.Fatal("expected dynamic FOR batch script not to unwrap")
		}
	})
}
