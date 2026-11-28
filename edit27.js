const fs=require("fs");const f="control-plane/README.md";let s=fs.readFileSync(f,"utf8");
const a=s.indexOf("- **Exclusion.** A preload task and a task that adds, removes or fails over a server");
if(a<0)throw 1;const b=s.indexOf("\n",a);
const line=s.slice(a,b);
const m=line.match(/Before each restart the step reads the topology again.*$/);
const nl="- **Exclusion.** A preload task is refused (`KX008`) while a task that adds, removes or fails over a server, restores the preferred primaries, or applies or restarts a configuration is unfinished; a task that adds, removes or lets a server leave, or applies or restarts a configuration, is refused (`KX009`) while a preload task is unfinished (migration `0046_preload_task_exclusion.sql`, and in the memory store). **A failover and the restore of the preferred primaries are never refused for a preload task**, a paused or a wedged one included: they keep the cluster available. The preload task copes: "+(m?m[0].charAt(0).toLowerCase()+m[0].slice(1):"");
s=s.slice(0,a)+nl+s.slice(b);fs.writeFileSync(f,s);
