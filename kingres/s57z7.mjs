import fs from 'node:fs'
function ed(f,pairs){let s=fs.readFileSync(f,'utf8');const crlf=s.includes('\r\n');if(crlf)s=s.replace(/\r\n/g,'\n');for(const [a,b] of pairs){const n=s.split(a).length-1;if(n!==1){console.error('count',n,f,a.slice(0,70));process.exit(1)}s=s.replace(a,()=>b)}if(crlf)s=s.replace(/\n/g,'\r\n');fs.writeFileSync(f,s)}
ed('internal/ops/ownertrust_test.go',[
[`	var out [][]any
	for _, r := range rows {
		if strings.Contains(sql, "'"+r[0].(string)+"'") {
			out = append(out, r)
		}
	}
	return out, nil`,`	var out [][]any
	for _, r := range rows {
		if strings.Contains(sql, "'"+r[0].(string)+"'") {
			if len(r) == 4 { // the attributes as the server reads them, from the flags of the row
				r = append(append([]any{}, r...), fmt.Sprintf("login=%v;superuser=%v;createrole=false;createdb=false;replication=false;bypassrls=false;memberof=;members=", r[3], r[2]))
			}
			out = append(out, r)
		}
	}
	return out, nil`]])
