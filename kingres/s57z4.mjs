import fs from 'node:fs'
function ed(f,pairs){let s=fs.readFileSync(f,'utf8');const crlf=s.includes('\r\n');if(crlf)s=s.replace(/\r\n/g,'\n');for(const [a,b] of pairs){const n=s.split(a).length-1;if(n!==1){console.error('count',n,f,a.slice(0,70));process.exit(1)}s=s.replace(a,()=>b)}if(crlf)s=s.replace(/\n/g,'\r\n');fs.writeFileSync(f,s)}
ed('internal/cli/commands_trusted.go',[
[`	var confirm string
	name :=`,`	var confirm, confirmDiff string
	name :=`],
[`		allowGroup, confirm = false, ""`,`		allowGroup, confirm, confirmDiff = false, "", ""`],
[`			fs.StringVar(&confirm, "confirm",`,`			fs.StringVar(&confirmDiff, "confirm-differences", "", "role names (comma separated) whose attributes or memberships differ between the server groups and that you checked on each server; without it such an add is refused")
			fs.StringVar(&confirm, "confirm",`],
[`			to["allowGroupRole"] = true
		}`,`			to["allowGroupRole"] = true
		}
		if confirmDiff != "" {
			var names []string
			for _, n := range strings.Split(confirmDiff, ",") {
				if n = strings.TrimSpace(n); n != "" {
					names = append(names, n)
				}
			}
			to["confirmDifferences"] = names
		}`],
[`	if on, _ := a["allowNonSuperuserOwners"].(bool); on {
		fmt.Fprintln(w, "\nthe deprecated`,`	if ws, _ := a["trustedOwnersWarnings"].([]any); len(ws) > 0 {
		fmt.Fprintln(w, "\nwarnings:")
		for _, x := range ws {
			fmt.Fprintf(w, "  %v\n", x)
		}
	}
	if on, _ := a["allowNonSuperuserOwners"].(bool); on {
		fmt.Fprintln(w, "\nthe deprecated`]])
ed('internal/cli/trusted_test.go',[[`"--confirm", "a,b", "--allow-group-role")`,`"--confirm", "a,b", "--allow-group-role", "--confirm-differences", "a")`],
[`to["allowGroupRole"] != true || to["remove"] != nil {`,`to["allowGroupRole"] != true || to["remove"] != nil || fmt.Sprint(to["confirmDifferences"]) != "[a]" {`]])
