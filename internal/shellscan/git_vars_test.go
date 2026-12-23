package shellscan

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A command that runs git and sets a variable git reads to find its repository in a way its text doesn't spell out reads as opaque: one it reads in, loops over, declares with computed words or through a name reference, gives a default or a value only known as it runs, or assigns with arithmetic. One that only sets other variables so, or sets one in the open, or sources a file, which the guard doesn't read, is read as it stands.
func TestReadMarksGitVariablesSetAsItRuns(t *testing.T) {
	isolate(t)
	// isolate sets these to nothing, which a default such as ${GIT_DIR:-.git} reads otherwise than unset.
	for _, name := range gitLocationVars {
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	// A shell gives what it runs this one, which bash sets again as it runs each command.
	t.Setenv("_", "/usr/bin/env")
	wd := t.TempDir()
	var message strings.Builder
	for i := range 400 {
		fmt.Fprintf(&message, "Line %d of the message, with `quotes`, $dollars and GIT_DIR named.\n", i)
	}
	var scripts strings.Builder
	for i := range maxShellSources {
		fmt.Fprintf(&scripts, "sh -c 'true %d'; ", i)
	}
	script := "set -e\n" + strings.Repeat("make build\ngo test ./...\ngit add -A\nif [ -f go.sum ]; then echo ok; fi\nfor f in *.go; do gofmt -l \"$f\"; done\nn=$((n+1))\n", 10)
	for _, c := range []struct {
		command string
		opaque  bool
	}{
		{"printf -v GIT_DIR %s ../.g; export GIT_DIR; git status", true},
		{`printf -v "$(echo GIT_DIR)" %s x; git status`, true},
		{`printf -v"$(echo GIT_DIR)" %s x; git status`, true},
		{`read v < f; printf -v"$v" %s x; git status`, true},
		{"read GIT_DIR < f && export GIT_DIR && git status", true},
		{"read -r -p 'tree? ' GIT_WORK_TREE; git status", true},
		{"builtin read -a GIT_INDEX_FILE < f; git status", true},
		{"mapfile -t GIT_DIR < f; git status", true},
		{"readarray -n 1 GIT_COMMON_DIR < f; git status", true},
		{"getopts a GIT_DIR; git status", true},
		{"for GIT_DIR in a b; do git status; done", true},
		{"export GIT_DIR=$(cat f); git status", true},
		{`declare GIT_WORK_TREE="$(cat f)"; git status`, true},
		{"GIT_DIR=$(cat f) git status", true},
		{"GIT_DIR=$UNSET_ELSEWHERE git status", true},
		{"GIT_INDEX_FILE=$(mktemp) git read-tree HEAD", true},
		{"tmp=$(mktemp); GIT_INDEX_FILE=$tmp git read-tree HEAD", true},
		{"GIT_WORK_TREE=$(pwd) git status", true},
		{"GIT_WORK_TREE=$(git rev-parse --show-toplevel) git status", true},
		{"GIT_DIR=$(git rev-parse --git-dir) git log -1", true},
		{"GIT_INDEX_FILE=/tmp/idx.$$ git add -A", true},
		{"GIT_INDEX_FILE=/tmp/idx.$RANDOM git add -A", true},
		// A part piko can read follows one it can't.
		{"GIT_DIR=$(cat f)$HOME git status", true},
		{"GIT_INDEX_FILE=$UNSET_ELSEWHERE$HOME/x git add -A", true},
		// A default the text doesn't spell out, or that isn't one, or of a variable bash sets itself.
		{"GIT_DIR=${GIT_DIR:-$(cat f)} git status", true},
		{"GIT_DIR=${GIT_DIR:+x} git status", true},
		{"f() { GIT_DIR=${1:-.git} git status; }; f x", true},
		{"read < f; GIT_DIR=${REPLY:-.git} git status", true},
		{"read GIT_DIR < f; GIT_DIR=${GIT_DIR:-.git} git status", true},
		{"GIT_DIR[0]=x; git status", true},
		{"GIT_DIR=(a b); git status", true},
		{`v=GIT_DIR; export "$v=$(cat f)"; git status`, true},
		{`export "GIT_DIR=$(cat f)"; git status`, true},
		{`command export "GIT_INDEX_FILE=$(cat f)"; git status`, true},
		// Whatever its value, a declaration the parser doesn't read as an assignment of one of them.
		{`x=/x/.git; export "GIT_DIR=$x"; git add -f new`, true},
		{`v=GIT_DIR; export "$v=/x/.git"; git add -f new`, true},
		{`export "GIT_DIR=/x/.git"; git status`, true},
		{`export "GIT_DIR"=/x/.git; git status`, true},
		{`export GIT_DI\R=/x/.git; git status`, true},
		{`export "GIT_DIR+=/x"; git status`, true},
		{`export "GIT_DIR=${x:=/x/.git}"; git status`, true},
		{`v=GIT_DIR; export "$v=${x:=/x/.git}"; git status`, true},
		{`x="A=1 GIT_DIR=/x/.git"; export $x; git status`, true},
		{`export {GIT_DIR,X}=/x/.git; git status`, true},
		{`export {X,GIT}_DIR=/x/.git; git status`, true},
		{`export {X,GIT}_DIR=${x:=/x/.git}; git status`, true},
		{`\export GIT_DIR=/x/.git; git status`, true},
		{`command export GIT_WORK_TREE=/x; git status`, true},
		{`command -p export GIT_DIR=/x/.git; git status`, true},
		{`command -- export "GIT_COMMON_DIR=/x/.git"; git status`, true},
		{`builtin export "GIT_INDEX_FILE=/x/.git/index"; git status`, true},
		{`declare -x "GIT_DIR=/x/.git"; git status`, true},
		{`typeset -x "GIT_DIR=/x/.git"; git status`, true},
		{`f() { local "GIT_DIR=/x/.git"; git status; }; f`, true},
		{`readonly "GIT_DIR=/x/.git"; git status`, true},
		{`eval 'export "GIT_DIR=/x/.git"'; git status`, true},
		// One whose name is only known as the command runs, in a command that names one of them.
		{`for v in GIT_DIR; do export "$v=/x/.git"; done; git add f`, true},
		{`setenv() { export "$1=$2"; }; setenv GIT_DIR /x/.git; git add f`, true},
		{`set -- GIT_DIR=/x/.git; export "$1"; git add f`, true},
		{`set -- GIT_DIR=/x/.git; export "$@"; git add f`, true},
		{`read -r v <<< GIT_DIR; export "$v=/x/.git"; git add f`, true},
		{`read -r <<< GIT_DIR=/x/.git; export "$REPLY"; git add f`, true},
		{`: GIT_DIR=/x/.git; export "$_"; git add f`, true},
		{`printf -v v %s GIT_WORK_TREE; export "$v=/x"; git add f`, true},
		{`export "$(echo GIT_DIR)=/x/.git"; git add f`, true},
		{"export `echo GIT_INDEX_FILE=/x/.git/index`; git add f", true},
		{`printf 'A=1\nGIT_COMMON_DIR=/x/.git\n' > e; export $(cat e); git add f`, true},
		{`for v in GIT_""DIR; do export "$v=/x/.git"; done; git add f`, true},
		{"for v in GIT_\\\nDIR; do export \"$v=/x/.git\"; done; git add f", true},
		{`IFS='"' read -r _ v <<< 'x"GIT_DIR'; export "$v=/x/.git"; git add f`, true},
		{`for v in GIT_DIR; do \export "$v=/x/.git"; done; git add f`, true},
		{`set -- GIT_DIR /x/.git; command export "$1=$2"; git add f`, true},
		{`for v in GIT_DIR; do declare -x "$v=/x/.git"; typeset -x "$v"=/x; readonly "$v=/x"; done; git add f`, true},
		{`f() { local -x "$1=/x/.git"; git add f; }; f GIT_DIR`, true},
		{`bash -c 'export "$1=/x/.git"; git add f' _ GIT_DIR`, true},
		{`bash -c 'for v in GIT_DIR; do export "$v=/x/.git"; done; git add f'`, true},
		{`eval 'for v in GIT_DIR; do export "$v=/x/.git"; done'; git add f`, true},
		{"v=GIT_DIR; " + scripts.String() + `eval 'export "$v=/x/.git"'; git add f`, true},
		{"v=GIT_DIR; " + scripts.String() + `eval '\export "$v=/x/.git"'; git add f`, true},
		{`unset GIT_DIR; export $(cat .env | xargs); git push`, true},
		// One whose name could be one of them from the text it spells out, in a command that says GIT.
		{`for v in DIR; do export "GIT_$v=/x/.git"; done; git add f`, true},
		{`for a in WORK; do export "GIT_${a}_TREE=/x"; done; git add f`, true},
		{`for v in GIT; do export "${v}_DIR=/x/.git"; done; git add f`, true},
		{`for v in G""IT; do export "${v}_DIR=/x/.git"; done; git add f`, true},
		{`for v in IT_DIR; do export "G$v=/x/.git"; done; : GIT; git add f`, true},
		{`for v in DIR; do export 'GIT_'$v=/x/.git; done; git add f`, true},
		{`for v in DIR; do export GIT\_$v=/x/.git; done; git add f`, true},
		{`export "GIT_$(echo INDEX)_FILE+=/x"; git add f`, true},
		{`for v in DIR; do declare "GIT_$v[0]=/x/.git"; done; git add f`, true},
		{`for v in DIR=/x; do export "GIT_$v"; done; git add f`, true},
		{`for v in COMMON_DIR; do command export "GIT_$v=/x/.git"; done; git add f`, true},
		{`bash -c 'for v in DIR; do export "GIT_$v=/x/.git"; done; git add f'`, true},
		{"v=DIR; " + scripts.String() + `eval 'export "GIT_$v=/x/.git"'; git add f`, true},
		// One of another variable, whose value one of them then takes.
		{`x=.g; y=/x/.git; export "x=$y"; GIT_DIR=$x git status`, true},
		{`x=.g; export "x=/x/.git"; GIT_DIR=$x git status`, true},
		{`x=.g; builtin export x=/x/.git; GIT_DIR=$x git status`, true},
		{`d=x; export "d=$(cat f)"; GIT_DIR=$d git status`, true},
		{`d=x; builtin declare "d=$(cat f)"; GIT_DIR=$d git status`, true},
		{"declare -n ref=GIT_DIR; ref=x; git status", true},
		{"local -n ref; git status", true},
		{": ${GIT_DIR:=$(cat f)}; git status", true},
		{"(( GIT_DIR = 5 )); export GIT_DIR; git status", true},
		{"(( GIT_DIR++ )); git status", true},
		{"(( GIT_COMMON_DIR += 1 )); git status", true},
		{"echo $(( GIT_WORK_TREE = 1 )); git status", true},
		{"for (( GIT_DIR = 1; 0; )); do :; done; git status", true},
		{"(( GIT_DIR[0] = 1 )); git status", true},
		{"a[GIT_DIR=1]=x; git status", true},
		{"let GIT_DIR=1; git status", true},
		{"let 'GIT_COMMON_DIR = 1'; git status", true},
		{`v=GIT_DIR; let "$v=1"; git status`, true},
		{`read v < f; let "$v"; git status`, true},
		{"builtin let GIT_INDEX_FILE=1; git status", true},
		{`read v < f; let "m=1, $v=2"; git status`, true},
		{`read v < f; let "m=($v=2)"; git status`, true},
		{`read v < f; let "m=$v++"; git status`, true},
		{`v=GIT_DIR=5; let "m=$v"; git status`, true},
		{`v=1; read v < f; let "$v"; git status`, true},
		{`read v < f; let "$v$HOME"; git status`, true},
		{"[[ 1 -eq GIT_DIR=1 ]]; git status", true},
		{"(( $v = 1 )); git status", true},
		{"v=GIT_DIR; [[ 1 -eq $v=1 ]]; git status", true},
		// An unquoted name that expands to nothing here still stands before the words that follow it.
		{"read v < f; printf -v $v %s x; git status", true},
		{"read -u $fd GIT_DIR; git status", true},
		{"printf -v GIT_DIR[0] %s x; git status", true},
		{`\declare -n ref=GIT_DIR; ref=x; git status`, true},
		{"env GIT_DIR=$(cat f) git status", true},
		{"env -u X GIT_WORK_TREE=$UNSET_ELSEWHERE git status", true},
		// Its value comes from another variable whose own is only known as the command runs.
		{"d=$(cat f); GIT_DIR=$d git status", true},
		{"d=$(cat f); e=$d/x; export GIT_DIR=$e; git status", true},
		{"d=x; read d < f; GIT_DIR=$d git status", true},
		{"d=x; for d in a b; do GIT_DIR=$d git status; done", true},
		// A default given to a variable already set leaves it what the command read into it.
		{"d=x; read d < f; env A=${d:=v} GIT_DIR=$d git status", true},
		{"d=x; read d < f; GIT_CONFIG_VALUE_0=${d:=v} GIT_DIR=$d git status", true},
		// The call is read without what a prefix before it assigns.
		{"A=${d:=/x/.git} GIT_DIR=$d git status", true},
		{"GIT_CONFIG_VALUE_0=${d:=/x/.git} GIT_DIR=$d git status", true},
		{"read < f; : ${REPLY:=v}; GIT_DIR=$REPLY git status", true},
		{"read -r -p x < f; env GIT_DIR=$REPLY A=${REPLY:=v} git status", true},
		{"mapfile -t < f; : ${MAPFILE:=v}; GIT_DIR=$MAPFILE git status", true},
		{"getopts a: o; : ${OPTARG:=v}; GIT_DIR=$OPTARG git status", true},
		{"a=(x$(cat f)); GIT_DIR=${a[0]} git status", true},
		{"a=(x$(cat f)); a+=(y); GIT_DIR=${a[0]} git status", true},
		{"d=$(cat f); d+=x; GIT_DIR=$d git status", true},
		{": ${d:=x$(cat f)}; GIT_DIR=$d git status", true},
		{"d=x; (( d = 5 )); GIT_DIR=$d git status", true},
		{"[[ $((n+=1))+GIT_DIR=1 -eq 1 ]]; git status", true},
		// In a script, read where its call runs it.
		{"sh -c 'read GIT_DIR < f; export GIT_DIR; git status'", true},
		{"A=1 bash -c 'read GIT_DIR < f; export GIT_DIR; git status'", true},
		{"d=x$(cat f) sh -c 'GIT_DIR=$d git status'", true},
		{"env d=$UNSET_ELSEWHERE sh -c 'GIT_DIR=$d git status'", true},
		{"d=.g sh -c 'GIT_DIR=$d git status'; d=$UNSET_ELSEWHERE sh -c 'GIT_DIR=$d git status'", true},
		{"env d=x sh -c 'GIT_DIR=$d git status'; env d=x$UNSET_ELSEWHERE sh -c 'GIT_DIR=$d git status'", true},
		{"eval 'read GIT_DIR < f'; git status", true},
		// In a script past the ones piko reads, whose own text names neither git nor a variable it reads.
		{scripts.String() + "v=GIT_DIR; eval 'let \"$v=1\"'; git status", true},
		{scripts.String() + "v=GIT_DIR; eval 'read \"$v\" < f'; git status", true},
		{scripts.String() + "v=GIT_DIR; eval 'declare -n r=$v; r=/x'; git status", true},
		// Sets nothing git reads, sets one in the open, or runs no git.
		{"export GIT_DIR=../.g; git status", false},
		{": ${GIT_DIR:=.g}; git status", false},
		{"GIT_DIR=${GIT_DIR:-.git} git status", false},
		{`export GIT_DIR="${GIT_DIR-.git}"; git status`, false},
		{"read GIT_DIR < f", false},
		{"export -n GIT_DIR; git status", false},
		{"for f in *; do git add \"$f\"; done", false},
		{"while read f; do git rm \"$f\"; done < list", false},
		{`read -r -p "ok? " ans; git push`, false},
		{`printf -v ts '%(%s)T' -1; git commit -m "$ts"`, false},
		{`printf -v stamp %s "$(date)"; git commit -m "$stamp"`, false},
		{"export GIT_PAGER=cat; git log", false},
		{"git ls-files -m | while read -r f; do git add \"$f\"; done", false},
		{"mapfile -t lines < f; git status", false},
		{"read -a REPLIES < f; : ${REPLY:=.g}; GIT_DIR=$REPLY git status", false},
		{"read < f; git add \"$REPLY\"", false},
		{"A=${d:=.g} git status; GIT_DIR=$d git status", false},
		{"n=0; (( n++ )); for (( i = 0; i < 3; i++ )); do git log -1; done", false},
		{`let "total = 1 + 2"; let i++; git status`, false},
		{"[[ $n -eq 3 ]] && git push", false},
		{"[[ ${#GIT_DIR} -eq 0 ]] && git status", false},
		{"git commit -F - <<'EOF'\n" + message.String() + "EOF", false},
		{script, false},
		{"echo \"GIT_DIR=$(cat f)\"; git commit -m \"GIT_DIR=$(cat f)\"", false},
		{"n=$(git rev-list --count HEAD); let \"m=$n+1\"; git tag v$m", false},
		{"d=$(cat f); d=.g; GIT_DIR=$d git status", false},
		{`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraheader GIT_CONFIG_VALUE_0="AUTHORIZATION: bearer $TOKEN" git fetch`, false},
		// Opaque only when Read inherits git config, as in a shell piko runs, which isolate drops.
		{`sudo -u ci env GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraheader GIT_CONFIG_VALUE_0="AUTHORIZATION: bearer $TOKEN" sh -c 'git fetch && make'`, false},
		// Declares another variable, by a name its text spells out.
		{`export "VERSION=$(git describe --always)"; git tag v1`, false},
		{`export "PATH=$PWD/bin:$PATH"; git status`, false},
		{`export {A,B}=1 "C=GIT_DIR=x" GIT_DIR; git status`, false},
		{`export A=GIT_DIR=x; declare B=-n; git status`, false},
		{`export -p; declare -p GIT_DIR; readonly "GIT_PAGER=cat"; git log`, false},
		{`command -v git; command -p git status`, false},
		{`f() { local "branch=$1"; git checkout "$branch"; }; f main`, false},
		{`command export "VERSION=$(git describe)"; builtin export "X=$(date)"; git tag v1`, false},
		{`declare "a=$(date)"; typeset "b=$(date)"; readonly "c=$(date)"; git status`, false},
		// Declares what a file or a command names, which the guard reads no more than a file the command sources.
		{"export $(grep -v '^#' .env | xargs) && git push", false},
		{`while read -r line; do export "$line"; done < .env; git push`, false},
		{`MY_GIT_DIR=x; export $(grep -v '^#' .env | xargs) && git push`, false},
		{`while read -r line; do export "$line"; done < .env; echo "$MY_GIT_DIR"; git push`, false},
		{`GIT_DIRECTORY=x GIT_DIR2=y; export $(cat .env); git push`, false},
		{`unset GIT_DIR; v=VERSION; export "$v=1" "PATH=$PWD/bin:$PATH"; git push`, false},
		{`unset GIT_DIR; export "VERSION=$(git describe)"; git push`, false},
		{`for x in NAME EMAIL; do export "GIT_AUTHOR_$x=a"; done; git commit -m x`, false},
		{`for x in AUTHOR COMMITTER; do export "GIT_${x}_NAME=$n"; done; git commit -m x`, false},
		{`for i in 0; do export "GIT_CONFIG_KEY_$i=user.name"; done; git commit -m x`, false},
		{`for v in GIT; do export "MY_$v=1"; done; git push`, false},
		{`for t in foo bar; do export "${t}_DIR=$PWD/$t"; done; git status`, false},
		{`for x in A; do export "VERSION_$x=1"; done; git tag v1`, false},
		{`export GIT_PAGER=cat; export $(cat .env); git push`, false},
		{`for v in GIT_DIR; do export "$v=/x/.git"; done; make`, false},
		{`export "$(cat f)"; git status`, false},
		{`builtin export "$(cat f)"; git status`, false},
		{scripts.String() + `v=X; eval 'export "$v=1"'; git status`, false},
		// Sets a variable of git's whose value piko doesn't check where a command spells it out.
		{"GIT_CEILING_DIRECTORIES=$(pwd) git status", false},
		{"export GIT_DISCOVERY_ACROSS_FILESYSTEM=$x; git status", false},
		{"GIT_OBJECT_DIRECTORY=$(mktemp -d) git status", false},
		// let spells out the variable it assigns.
		{`for i in 1 2; do let "m=$i*2"; git log -$m; done`, false},
		{`read n < f; let "total += $n"; builtin let "k = $n % 3"; git status`, false},
		// A script read in several places, or whose call gives it the variable, in the script it starts too.
		{"for r in a b; do (cd $r && R=$r bash -c 'git status'); done; A=1 bash -c 'git status'; A=$(cat f) bash -c 'git status'", false},
		{"env d=.g sh -c 'GIT_DIR=$d git status'", false},
		{"env d=.g sh -c \"sh -c 'GIT_DIR=\\$d git status'\"", false},
		{"d=$(cat f); env d=.g sh -c 'GIT_DIR=$d git status'", false},
		{scripts.String() + "eval 'read -r line'; git status", false},
		// The guard doesn't read a file a command sources.
		{"source venv/bin/activate && git status", false},
		{". ./scripts/env.sh && git push", false},
		{"git pull && source .venv/bin/activate && pytest", false},
		{"source ~/miniconda3/bin/activate base && git status", false},
		{". ~/.nvm/nvm.sh && nvm use && git log", false},
	} {
		if got := Read(c.command, wd, nil).Opaque; (got != "") != c.opaque {
			t.Errorf("Read(%.80q) opaque %q, want opaque=%v", c.command, got, c.opaque)
		}
	}
}

// A script is marked in each reading a call gives it, whichever queue holds it: one only env -S gives, one read again with every value the call's words may give a variable, and one a cap drops from those.
func TestReadMarksGitVariablesInScriptsReadLater(t *testing.T) {
	isolate(t)
	for _, name := range gitLocationVars {
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	wd := t.TempDir()
	var splits strings.Builder
	for i := range maxShellSources {
		fmt.Fprintf(&splits, "env -S 'true %d'; ", i)
	}
	const (
		reads   = "read sets GIT_DIR to a value only known when it runs"
		sets    = "it sets GIT_DIR to a value only known when it runs"
		dropped = "it hands shells more scripts than the 16 piko reads"
	)
	for _, c := range []struct{ command, opaque string }{
		// Only in the line env -S gives, with what its call gives it.
		{`env -S 'bash -c "read GIT_DIR < f; export GIT_DIR; git status"'`, reads},
		{`d=$(cat f) env -S "bash -c 'GIT_DIR=\$d git status'"`, sets},
		{`d=x; read d < f; export d; env -S "bash -c 'GIT_DIR=\$d git status'"`, sets},
		{`env -S "bash -c 'git status'"`, ""},
		{`d=$(cat f); env -S "d=.g bash -c 'GIT_DIR=\$d git status'"`, ""},
		// Dropped from those lines at their cap.
		{splits.String() + `env -S 'bash -c "read GIT_DIR < f; export GIT_DIR; git status"'`, dropped},
		{splits.String() + `env -S 'true 16'; git status`, ""},
		// Its own reading knows v, and the further one a cap drops, which may leave v unset, is judged by its text.
		{splits.String() + `nice caffeinate env v=A nice bash -c 'export "$v=x"'; : GIT_DIR; git status`, "export sets a variable whose name is only known as it runs, and the command names one git reads to find its repository"},
		{`nice caffeinate env v=A nice bash -c 'export "$v=x"'; : GIT_DIR; git status`, ""},
		// A word past a command piko doesn't list as a wrapper.
		{`nice caffeinate env GIT_DIR=$UNSET_ELSEWHERE git status`, sets},
		{`nice caffeinate env GIT_DIR=$UNSET_ELSEWHERE bash -c 'git status'`, sets},
		{`nice caffeinate env d=$UNSET_ELSEWHERE bash -c 'GIT_DIR=$d git status'`, sets},
		{`nice caffeinate env A=1 git commit -m "GIT_DIR=$(cat f)"`, ""},
		{`env A=1 git grep "GIT_DIR=$(cat f)" sh`, ""},
		// Such a command may not pass on the value before it, which leaves an earlier one, or the one the variable held.
		{`nice env d=$UNSET_ELSEWHERE caffeinate env d=.g nice bash -c 'GIT_DIR=$d git status'`, sets},
		{`d=x; read d < f; export d; env d=.g nice caffeinate bash -c 'GIT_DIR=$d git status'`, sets},
		{`read d < f; export d; env d=.g nice caffeinate bash -c 'GIT_DIR=$d git status'`, sets},
		{`env v=GIT_DIR nice caffeinate env v=A nice bash -c 'export "$v=/x"; git status'`, "export sets GIT_DIR in a word piko doesn't read as an assignment"},
		// find doesn't pass v=A on, so the script has the v exported before the call, whose value piko knows.
		{`export v=GIT_DIR; nice find . v=A -exec bash -c 'export "$v=/x"; git status' \;; v=A`, "export sets GIT_DIR in a word piko doesn't read as an assignment"},
		// It may leave the variable unset, which says nothing the value doesn't.
		{`env d=.g nice caffeinate bash -c 'GIT_DIR=$d git status'`, ""},
		{`env d=.g timeout 5 bash -c 'GIT_INDEX_FILE=$d git add -A'`, ""},
		// The last value wins where nothing can keep it from the script.
		{`d=$(cat f) env d=.g bash -c 'GIT_DIR=$d git status'`, ""},
		// One read with and without what moves it, or with config only known as it runs, knows the same variables in each.
		{`d=.g env -C a bash -c 'GIT_DIR=$d git status'`, ""},
		{`d=.g GIT_CONFIG_KEY_0=$UNSET_ELSEWHERE bash -c "env e=\$d bash -c 'GIT_DIR=\$e git status'"`, ""},
		{`d=$(cat f) env -C a bash -c 'GIT_DIR=$d git status'`, sets},
		{`d=$(cat f) GIT_CONFIG_KEY_0=$UNSET_ELSEWHERE bash -c 'GIT_DIR=$d git status'`, sets},
		// One a script gives another before its own call's values are there may say more is unknown than the same one given with them, and the two read as one.
		{`e=x; env d= bash -c "e=x\$d bash -c 'GIT_DIR=\$e git status'"; e=x bash -c 'GIT_DIR=$e git status'`, sets},
		{`env d= bash -c "e=x\$d bash -c 'GIT_DIR=\$e git status'"; bash -c "e=x bash -c 'GIT_DIR=\$e git status'"`, sets},
		{`env d= bash -c "e=x bash -c 'GIT_DIR=\$e git status'"; bash -c "e=x\$(cat f) bash -c 'GIT_DIR=\$e git status'"`, sets},
		// A script is read once the command is, when a variable may be known again, or no longer be.
		{`export d=x; read d < f; bash -c 'GIT_DIR=$d git status'; d=x`, sets},
		{`d=x true; bash -c 'GIT_DIR=$d git status'; export d=x$(cat f)`, sets},
		{`: ${GIT_DIR:=$(cat f)}; git status`, "it sets GIT_DIR to a default only known when it runs"},
		// A command opaque for another reason keeps it, whether its own reading gives it or a further one does.
		{`$(cat f) x; read GIT_DIR < f; git status`, "its command name is only known when it runs"},
		{`env -S 'git\_status'; read GIT_DIR < f; git status`, "env -S's string holds a backslash or a line break, which env reads otherwise than bash"},
		{`read GIT_DIR < f; watch git status`, reads},
	} {
		if got := Read(c.command, wd, nil).Opaque; got != c.opaque {
			t.Errorf("Read(%q) opaque %q, want %q", strings.TrimPrefix(c.command, splits.String()), got, c.opaque)
		}
	}
}

// A call's prefix and a subshell give a variable a value for as long as they run, after which the shell has back the one before, which piko no longer reads. A git call that may have it reads as opaque; one after a prefix or a subshell that hid nothing, or a value the command gives since, is read as it stands.
func TestReadMarksGitVariablesAPrefixOrASubshellHid(t *testing.T) {
	isolate(t)
	for _, name := range gitLocationVars {
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	wd := t.TempDir()
	const (
		sets  = "it sets GIT_DIR to a value only known when it runs"
		dir   = "a git call may have another value of GIT_DIR than the last it gives"
		alias = "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0='!git -C /x status'; "
	)
	for _, c := range []struct{ command, opaque string }{
		// A variable one of git's takes its value from.
		{"read d < f; export d; d=.git true; GIT_DIR=$d git status", sets},
		{"d=/x/.git; d=.git true; GIT_DIR=$d git status", sets},
		{"d=/x; d+=/.git true; GIT_DIR=$d git status", sets},
		{"d=/x/.git; (d=.git); GIT_DIR=$d git status", sets},
		{"d=$(cat f); (d=.git); GIT_DIR=$d git status", sets},
		{"d=/x/.git; x=$(d=.git; echo $d); GIT_DIR=$d git status", sets},
		{"d=/x/.git; cat <(d=.git; echo $d); GIT_DIR=$d git status", sets},
		{`export e="$(cat f)"; (export e=.git); nice bash -c 'GIT_DIR=$e git status'`, sets},
		{"export d=/x/.git; d=.git true; bash -c 'GIT_DIR=$d git status'", sets},
		{"export d=/x/.git; bash -c 'd=.git true; GIT_DIR=$d git status'", sets},
		{"d=/x/.git bash -c 'd=.git true; GIT_DIR=$d git status'", sets},
		{"env d=/x/.git bash -c 'd=.git true; GIT_DIR=$d git status'", sets},
		{"d=/x/.git; d=.git true; d=.git true; GIT_DIR=$d git status", sets},
		// One variable given two values reads so inside the subshell too, where the second is the one it has.
		{"d=/tmp/a; (d=/tmp/b; GIT_DIR=$d git add -A)", sets},
		// A prefix before export and the like, an array a subshell gives, and a value given on a heredoc's line, before its text.
		{"d=/x/.git; d=.git export X=1; GIT_DIR=$d git status", sets},
		{"d=/x/.git; (d=(.git)); GIT_DIR=$d git status", sets},
		{"cat <<E; d=/x/.git\n$(true)\nE\nd=.git true; GIT_DIR=$d git status", sets},
		// A script run where the value lasts, and where it didn't.
		{"d=/x/.git true; bash -c 'd=.git true; GIT_DIR=$d git status'; export d=/x/.git; bash -c 'd=.git true; GIT_DIR=$d git status'", sets},
		{"d=/x/.git true; bash -c 'd=.git true; GIT_DIR=$d git status'; export d=/x/.git; bash -c 'd=.git true; GIT_DIR=$d git status'; d=y", sets},
		{`bash -c "d=/x/.git true; bash -c 'd=.git true; GIT_DIR=\$d git status'"; export d=/x/.git; bash -c 'd=.git true; GIT_DIR=$d git status'`, sets},
		// The last line doesn't parse, so each is read apart.
		{"x=$(echo a subshell longer than the lines after it)\nd=/x/.git\nd=.git true; GIT_DIR=$d git status\n)", sets},
		// One of git's own, for a call that isn't given it.
		{"export GIT_DIR=/x/.git; GIT_DIR=.git true; git status", dir},
		{"export GIT_DIR=/x/.git; GIT_DIR=.git git status; git log", dir},
		{"export GIT_DIR=/x/.git; (export GIT_DIR=.git; git status); git log", dir},
		{"export GIT_DIR=/x/.git; GIT_DIR=.git true; bash -c 'git status'", dir},
		{"export GIT_DIR=/x/.git; GIT_DIR=.git true; nice env A=1 git status", dir},
		{"export GIT_WORK_TREE=/x; GIT_WORK_TREE=. true; git status", "a git call may have another value of GIT_WORK_TREE than the last it gives"},
		// Config that may define an alias.
		{alias + "GIT_CONFIG_KEY_0=user.name true; git z", "a git call may have another value of GIT_CONFIG_KEY_0 than the last it gives"},
		{alias + "GIT_CONFIG_VALUE_0=x true; git z", "a git call may have another value of GIT_CONFIG_VALUE_0 than the last it gives"},
		{"export GIT_CONFIG_PARAMETERS=\"'alias.z=!git -C /x status'\"; (export GIT_CONFIG_PARAMETERS=); GIT_CONFIG_PARAMETERS=\"'a.b=c'\" true; git z", "a git call may have another value of GIT_CONFIG_PARAMETERS than the last it gives"},
		// Nothing was there to hide.
		{"GIT_INDEX_FILE=/tmp/i git read-tree HEAD; git status", ""},
		{"GIT_INDEX_FILE=/tmp/i git add -A; GIT_INDEX_FILE=/tmp/j git add -A; git status", ""},
		{"GIT_INDEX_FILE=/tmp/i git add -A; bash -c 'GIT_INDEX_FILE=/tmp/j git add -A; git status'", ""},
		{"GIT_INDEX_FILE=/tmp/i git add -A; A=1 bash -c 'GIT_INDEX_FILE=/tmp/j git add -A; git status'", ""},
		{"(export GIT_INDEX_FILE=/tmp/i; git add -A); (export GIT_INDEX_FILE=/tmp/j; git add -A); git status", ""},
		{"FOO=1 make; git status", ""},
		{"GIT_PAGER=cat git log; GIT_PAGER=less git diff; git status", ""},
		{"GIT_EDITOR=true git rebase --continue; git push", ""},
		{"(cd sub && export X=1 && make); git status", ""},
		{`GIT_DIR="${GIT_DIR:-.git}" git log -1; GIT_DIR="${GIT_DIR:-.git}" git status`, ""},
		{"GIT_INDEX_FILE=/tmp/i export X=1; GIT_INDEX_FILE=/tmp/j git add -A; git status", ""},
		{"cat <<E; GIT_INDEX_FILE=/tmp/i git add -A\n$(date)\nE\nGIT_INDEX_FILE=/tmp/j git add -A; git status", ""},
		// Nor where the call is given its own, the command has given another since, or it's the same.
		{"export GIT_DIR=.git; GIT_DIR=a/.git git log; GIT_DIR=.git git status", ""},
		{"d=a; d=b make; d=.git; GIT_DIR=$d git status", ""},
		{"export d=.git; d=.git make; GIT_DIR=$d git status", ""},
		{"d=.git; (cd sub && d=.git make); GIT_DIR=$d git status", ""},
		{"export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraheader GIT_CONFIG_VALUE_0=a; GIT_CONFIG_VALUE_0=b git fetch; git push", ""},
		{"tag=v1; tag=v2 make release; git push origin $tag", ""},
		// An unset, or a variable a function or a script doesn't have, leaves none.
		{"unset GIT_DIR; git status", ""},
		{"unset GIT_DIR GIT_WORK_TREE; cd sub && git status", ""},
		{"export GIT_DIR=.git; git log; unset GIT_DIR; git status", ""},
		{"env -u GIT_DIR git status", ""},
		{`f() { local dir=$1; git -C "$dir" log; }; f sub`, ""},
	} {
		if got := Read(c.command, wd, nil).Opaque; got != c.opaque {
			t.Errorf("Read(%q) opaque %q, want %q", c.command, got, c.opaque)
		}
	}
}

// git's -C, --git-dir and --work-tree take a variable piko holds a value for as it stands, whatever an assignment made that value of. One a call reads into, a loop sets or a declaration sets in a word the parser doesn't read as an assignment, or whose value one piko knows hid in a prefix or a subshell, makes the command opaque, and so does a substitution in the option's own word.
func TestReadMarksGitOptionsOfUnseenVariables(t *testing.T) {
	isolate(t)
	t.Setenv("DIR", "")
	if err := os.Unsetenv("DIR"); err != nil {
		t.Fatal(err)
	}
	wd := t.TempDir()
	const why = "an option git reads before its subcommand is only known when the command runs"
	for _, option := range []string{`-C "%s"`, `--git-dir="%s"`, `--work-tree "%s"`} {
		git := func(value string) string { return "git " + fmt.Sprintf(option, value) + " status" }
		for _, c := range []struct{ command, opaque string }{
			{"x=.; y=/x; export \"x=$y\"; " + git("$x"), why},
			{git("$(cat f)$HOME"), why},
			{"d=.; read d < f; " + git("$d"), why},
			{"d=/x; d=. true; " + git("$d"), why},
			{"d=/x; (d=.); " + git("$d"), why},
			{"d=$(cat f); " + git("$d"), ""},
			{"root=$(git rev-parse --show-toplevel); " + git("$root"), ""},
			{"f() { local dir=$1; " + git("$dir") + "; }; f sub", ""},
			{"d=sub; " + git("$d"), ""},
			{git("$HOME/x"), ""},
		} {
			if got := Read(c.command, wd, nil).Opaque; got != c.opaque {
				t.Errorf("Read(%q) opaque %q, want %q", c.command, got, c.opaque)
			}
		}
	}
	for _, c := range []struct {
		command string
		opaque  bool
	}{
		{`d=.; mapfile -t d < f; git -C "$d" status`, true},
		{`d=.; for d in $(cat f); do git -C "$d" status; done`, true},
		{`a=(/x); (a=(.)); git -C "${a[0]}" status`, true},
		{`a=($(pwd)); (a=(.)); git -C "${a[0]}" status`, true},
		{`d=$(pwd); (d=.); git -C "$d" status`, true},
		// A call's prefix leaves the variable what it held.
		{`d=.; read d < f; d=. bash -c true; git -C "$d" status`, true},
		// Two values piko knows, even where git takes the one that passes.
		{`dir=sub; (dir=$dir/a; git -C "$dir" status)`, true},
		// What the variable is given last decides.
		{`d=$(pwd); read d < f; git -C "$d" status`, true},
		{`d=$(cat f); d=. true; git -C "$d" status`, true},
		{`f() { local d=$1; read d < f; git -C "$d" status; }; f sub`, true},
		{`d=.; read d < f; d=$(pwd); git -C "$d" status`, false},
		// One an assignment makes of another.
		{`d=.; read d < f; e=$d; git -C "$e" status`, false},
		{`d=.; read d < f; e=$(pwd)/$d; git -C "$e" status`, false},
		{`d=.; read d < f; d+=/x; git -C "$d" status`, false},
		{`d=.; read d < f; a=(x "$d"); git -C "${a[1]}" status`, false},
		{`a=($(pwd)); read a < f; a+=(x); git -C "${a[0]}" status`, false},
		{`a=(.); a[0]=/x; git -C "${a[0]}" status`, false},
		{`d=.; read d < f; : ${e:=$d/x}; git -C "$e" status`, false},
		{`d=.; read d < f; : ${d:=$(pwd)}; git -C "$d" status`, false},
		{`i=0; read i < f; (( i++ )); git -C "r$i" status`, false},
		{`for d in */; do d=${d%/}; git -C "$d" status; done`, false},
		{`for d in a b; do p=sub/$d; git -C "$p" status; done`, false},
		{`while read -r d; do d=${d%/}; git -C "$d" status; done < f`, false},
		{`for d in a b; do (d=sub/$d; git -C "$d" status); done`, false},
		// In a script, by what its call gives it.
		{`export d=.; read d < f; bash -c 'git -C "$d" status'`, true},
		{`d=.; read d < f; e=. d=$d bash -c 'git -C "$d" status'`, false},
		{`export e=.; d=.; read d < f; env e=$d nice bash -c 'git -C "$e" status'`, false},
		{`export d=/x; d=. true; bash -c 'git -C "$d" status'`, true},
		{`bash -c 'd=.; read d < f; git -C "$d" status'`, true},
		{`export d=.; read d < f; bash -c 'git -C "$d" status'; d=.`, true},
		{`export d=.; A=1 bash -c 'git -C "$d" status'; read d < f; A=1 bash -c 'git -C "$d" status'; d=.`, true},
		{`export d=.; read d < f; env d=sub nice caffeinate bash -c 'git -C "$d" status'`, true},
		{`export d=.; read d < f; env d=sub bash -c 'git -C "$d" status'; d=.`, false},
		{`export d=.; read d < f; d=sub bash -c 'git -C "$d" status'; d=.`, false},
		{`export d=.; read d < f; env d=$d nice caffeinate bash -c 'git -C "$d" status'; d=x`, true},
		// Past a word that sets a variable nothing holds, only the reading with the words says so.
		{`export d=.; read d < f; env x=1 d=$d nice bash -c 'git -C "$d" status'`, true},
		{`export d=.; d=.$(pwd); bash -c 'git -C "$d" status'; read d < f; bash -c 'git -C "$d" status'; d=x`, true},
		{`export d=.; read d < f; bash -c 'git -C "$d" status'; d=.$(pwd); bash -c 'git -C "$d" status'; d=x`, true},
		{`export d=.; d=.$(pwd); bash -c 'git -C "$d" status'; d=x`, false},
		{`export d=.; d=. bash -c 'read d < f'; git -C "$d" status`, false},
		{`export d=.; read e < f; env d=$e nice bash -c 'echo hi'; bash -c 'GIT_DIR=$d git status'`, false},
		{`export d=.; bash -c 'git -C "$d" status'; read d < f; A=1 bash -c 'git -C "$d" status'; d=.`, true},
		// However a substitution's output gets there.
		{`export root=$(git rev-parse --show-toplevel); git -C "$root" status`, false},
		{`f() { local root=$(git rev-parse --show-toplevel); git -C "$root" status; }; f`, false},
		{`readonly root=$(git rev-parse --show-toplevel); declare d=$(pwd); git -C "$root" status; git -C "$d" status`, false},
		{`root="$(git rev-parse --show-toplevel)"; git -C "$root/sub" log`, false},
		{`root=$(git rev-parse --show-toplevel); pkg=$root/pkg; git -C "$pkg" status`, false},
		{`root=$(pwd); root+=/sub; git -C "$root" status`, false},
		{`d=$(mktemp -d)/repo; git init "$d"; git -C "$d" status`, false},
		{`(d=$(mktemp -d); d=$d/repo; git init "$d"; git -C "$d" status)`, false},
		{`dir=$(cd "$(dirname "$0")" && pwd); git -C "$dir" log`, false},
		{`for f in a b; do d=$(dirname "$f"); git -C "$d" status; done`, false},
		{`: "${DIR:=$(pwd)}"; git -C "$DIR" status`, false},
		{`dirs=($(ls)); git -C "${dirs[0]}" status`, false},
		// In a subshell too, whatever the variable held.
		{`(dirs=($(ls -d */)); git -C "${dirs[0]}" status)`, false},
		{`mapfile -t dirs < f; (dirs=($(ls -d */)); git -C "${dirs[0]}" status)`, false},
		{`root=.; (root=$(git rev-parse --show-toplevel); git -C "$root" status)`, false},
		{`d=sub; (cd "$d" && d=$(pwd) && git -C "$d" status)`, false},
		{`read -r d < f; (d=$(realpath "$d"); git -C "$d" status)`, false},
		{`for d in a b; do (d=$(realpath "$d"); git -C "$d" status); done`, false},
		{`d=a; (d=$(pwd); (true); A=1 true; git -C "$d" status)`, false},
		{`d=a; x=$(d=$(pwd); git -C "$d" status)`, false},
		{`d=a; diff <(d=$(pwd); git -C "$d" status) f`, false},
		{"d=a; (d=$(pwd); cat <<E; git -C \"$d\" status)\n$(ls)\nE", false},
		{`export d=a; (d=$(pwd); bash -c 'git -C "$d" status')`, false},
		{`export root=$(pwd); bash -c 'git -C "$root" status'`, false},
		{`root=.; R=$(pwd) root=$R; root=. bash -c 'git -C "$root" status'`, false},
		// Arguments, arithmetic, and what nothing sets.
		{`i=0; (( i++ )); git -C "r$i" log`, false},
		{`f() { D="$1/x" bash -c 'git -C "$D" log'; }; f sub`, false},
		{`bash -c 'dir=$1; git -C "$dir" log' _ sub`, false},
		{`while getopts C: o; do case $o in C) dir=$OPTARG;; esac; done; git -C "$dir" log`, false},
		{`d=.; getopts C: d; git -C "$d" status`, false},
		{`DIR=${DIR:-sub}; git -C "$DIR" status`, false},
		// Past git's options, and once the variable has a value piko knows.
		{`d=.; read d < f; git log -1 -- "$d"`, false},
		{`for d in a b; do echo $d; done; d=sub; git -C "$d" status`, false},
		{`d=sub bash -c 'git -C "$d" status'; for d in a b; do echo $d; done`, false},
	} {
		if got := Read(c.command, wd, nil).Opaque; (got != "") != c.opaque {
			t.Errorf("Read(%q) opaque %q, want opaque=%v", c.command, got, c.opaque)
		}
	}
	// GIT_DIR takes none of them.
	for _, command := range []string{`d=$(cat f); GIT_DIR=$d git status`, `f() { local d=$1; GIT_DIR=$d git status; }; f sub`, `GIT_DIR=$1 git status`, `d=.; read d < f; e=$d; GIT_DIR=$e git status`, `d=.; read d < f; d=$d bash -c 'GIT_DIR=$d git status'`} {
		if Read(command, wd, nil).Opaque == "" {
			t.Errorf("Read(%q) isn't opaque", command)
		}
	}
}

// What a prefix hides counts when the command or the environment it is given set it, not when the shell inherits it, as every shell piko runs does its GIT_CONFIG_ entries.
func TestReadCountsOnlyWhatTheCommandSetBeforeAPrefix(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	alias := map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "alias.z", "GIT_CONFIG_VALUE_0": "!git -C /x status", "d": "/x/.git", "GIT_INDEX_FILE": "/x/.git/index"}
	for _, command := range []string{
		"GIT_CONFIG_KEY_0=user.name true; git z",
		"GIT_CONFIG_VALUE_0=x git commit -m x; git log",
		"d=.git true; GIT_DIR=$d git status",
		"GIT_INDEX_FILE=/tmp/i git add -A; git status",
	} {
		if got := Read(command, wd, alias).Opaque; got == "" {
			t.Errorf("Read(%q) given %v isn't opaque", command, alias)
		}
	}
	for name, v := range alias {
		t.Setenv(name, v)
	}
	for _, command := range []string{
		"GIT_CONFIG_KEY_0=user.name git commit -m x; git log",
		"GIT_CONFIG_VALUE_0=x git commit -m x; git log",
		"d=.git true; GIT_DIR=$d git status",
		"GIT_INDEX_FILE=/tmp/i git add -A; GIT_INDEX_FILE=/tmp/j git add -A; git status",
	} {
		if got := Read(command, wd, nil).Opaque; got != "" {
			t.Errorf("Read(%q) with the shell's own values opaque %q", command, got)
		}
	}
}

// Following which variables are only known as the command runs adds no reading of a script, which could take the place of one that says where the script moves: at the cap on the values a call's words give a variable, a command reads the same directories whether or not another of its variables is one of those.
func TestReadMarksTakeNoReading(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	dirs := func(first string) []string {
		return Read(first+`; export d; env d=z e=a nice caffeinate env e=b nice caffeinate env e=c nice caffeinate env e=x/../../up nice caffeinate env e=y nice bash -c 'echo $d; cd "$e" && make'`, wd, nil).Dirs
	}
	want := filepath.Join(filepath.Dir(wd), "up")
	if got, plain := dirs("read d < f"), dirs("true"); !slices.Equal(got, plain) || !slices.Contains(got, want) {
		t.Errorf("reads %q after a read of d, and %q without one; want them alike, with %s", got, plain, want)
	}
}

// A value the command's environment is given can name one of git's variables as its text can.
func TestReadDeclarationsNamedByTheEnvironment(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	for _, c := range []struct {
		command string
		env     map[string]string
		opaque  bool
	}{
		{`export "$N=/x/.git"; git add f`, map[string]string{"N": "GIT_DIR"}, true},
		{`for v in $N; do export "$v=/x/.git"; done; git add f`, map[string]string{"N": "GIT_DIR"}, true},
		{`for v in $N; do export "$v=/x/.git"; done; git add f`, map[string]string{"N": "MY_GIT_DIR"}, false},
		{`export $(cat .env); git push`, map[string]string{"GIT_PAGER": "cat"}, false},
		{`for v in $N; do export "${v}_DIR=/x/.git"; done; git add f`, map[string]string{"N": "GIT"}, true},
		{`for v in $N; do export "${v}_DIR=/x/.git"; done; git add f`, map[string]string{"N": "tmp"}, false},
	} {
		if got := Read(c.command, wd, c.env).Opaque; (got != "") != c.opaque {
			t.Errorf("Read(%q) with %v opaque %q, want opaque=%v", c.command, c.env, got, c.opaque)
		}
	}
}

// A declaration's word is read one brace alternative at a time, up to as many as any other word's, so one with millions costs no more than one of those.
func TestReadDeclaredWordsAreBounded(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	command := func(words int) string { return fmt.Sprintf("export x{1..%d}=1; git status", words) }
	// The first reading allocates what later ones reuse.
	Read(command(2*maxPathFields), wd, nil)
	most := allocated(func() { Read(command(2*maxPathFields), wd, nil) })
	if got := allocated(func() { Read(command(3000000), wd, nil) }); got > 2*most {
		t.Errorf("3000000 words allocated %d bytes, and %d words %d", got, 2*maxPathFields, most)
	}
	if got := Read(command(3000000), wd, nil).Opaque; got == "" {
		t.Error("a declaration of 3000000 words reads as one piko read all of")
	}
}

// Reading a word as the arithmetic let and a [[ ]] comparison make of it leaves the variables as they were, so what follows is read as after a comparison that makes none.
func TestReadArithmeticLeavesTheVariables(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	dirs := func(op string) []string {
		var out []string
		for _, call := range Read("n=0; [[ $((n+=1)) "+op+" 1 ]]; git -C p$n status", wd, nil).GitCalls {
			out = append(out, call.Dir)
		}
		return out
	}
	if got, want := dirs("-eq"), dirs("=="); len(got) != 1 || !slices.Equal(got, want) {
		t.Errorf("git runs in %q after -eq, and in %q after ==", got, want)
	}
}
