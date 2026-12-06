import fs from 'node:fs'
const f='internal/cli/commands_trusted.go';let s=fs.readFileSync(f,'utf8')
const a='\tif on, _ := a["allowNonSuperuserOwners"].(bool); on {\n\t\tfmt.Fprintln(w, "\nthe deprecated'
console.log(s.split(a).length)
if(s.split(a).length===2){s=s.replace(a,()=>'\tif ws, _ := a["trustedOwnersWarnings"].([]any); len(ws) > 0 {\n\t\tfmt.Fprintln(w, "\nwarnings:")\n\t\tfor _, x := range ws {\n\t\t\tfmt.Fprintf(w, "  %v\n", x)\n\t\t}\n\t}\n'+a);fs.writeFileSync(f,s)}
