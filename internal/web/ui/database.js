'use strict';
const node=id=>document.getElementById(id);
const collection='/api/v1/database-contracts';
const names={expand:'扩展结构',dual_write:'兼容写入',backfill:'分段回填',switch_reads:'消费者切读',retire_old_write:'退出旧写'};
const ascii=document.createElement('input');ascii.type='checkbox';ascii.name='ascii';
const asciiLabel=document.createElement('label');asciiLabel.append(ascii,'新字段使用 ASCII 字符集');node('create').insertBefore(asciiLabel,node('create').querySelector('button'));
let token='',current=null;
const notice=text=>{node('notice').textContent=text;};
function listen(el,event,handle){
  el.addEventListener(event,async e=>{if(event==='submit')e.preventDefault();try{await handle(e);}catch(error){notice(error.message);}});
}
async function api(path,method='GET',payload){
  const headers={Authorization:'Bearer '+token};
  if(method!=='GET'){headers['Content-Type']='application/json';headers['Idempotency-Key']=crypto.randomUUID();}
  const result=await fetch(path,{method,headers,body:JSON.stringify(payload)});
  const data=await result.json();if(!result.ok)throw Error(data.error||String(result.status));return data;
}
const item=text=>{const li=document.createElement('li');li.textContent=text;return li;};
const endpoint=()=>collection+'/'+encodeURIComponent(current.id);
const form=id=>Object.fromEntries(new FormData(node(id)));
async function change(action,data={}){
  render(await api(endpoint()+'/'+action,'POST',{revision:current.revision,baseline:current.baseline,...data}));
  notice('记录已更新');
}
function render(c){
  current=c;node('detail').hidden=!c;if(!c)return;
  node('title').textContent=c.name;
  node('baseline').textContent='方案 '+c.id+' · 修订 '+c.revision+' · 基线 '+c.baseline;
  node('columns').textContent=c.metadata.table+' · '+c.old_column+' → '+c.new_column+' · 主键 '+c.primary_key+' · 索引 '+c.metadata.indexes.map(i=>i.name+'('+i.column+')').join('、');
  node('consumers').replaceChildren(...c.consumers.map(v=>item(v.repository+' · '+v.owner+' · '+(v.dynamic?(v.claim||'动态引用待认领'):(v.references||[]).join('、'))+' · '+(v.read_mode||'待观测')+' · '+(v.observed_commit||v.commit)+' '+(v.evidence||''))));
  node('observe').elements.repo.replaceChildren(...c.consumers.map(v=>new Option(v.owner+' · '+v.repository,v.repository)));
  node('packages').replaceChildren(...c.packages.map(p=>{
    const li=item(names[p.stage]+' · '+(p.approved_by||'待批准')+' ');
    if(!p.approved_by){const btn=document.createElement('button');btn.textContent='批准'+names[p.stage];listen(btn,'click',()=>change('approve',{stage:p.stage}));li.append(btn);}return li;
  }));
  node('progress').textContent='原始 '+c.rows+' 行 · 已核对主键 '+c.watermark+(c.backfill_complete?' · 回填完毕':'');
  node('batches').replaceChildren(...(c.batches||[]).map(b=>item(b.first+'–'+b.last+' · 更新 '+b.updated+' 行 · 跳过 '+b.skipped+' 行')));
  node('diffs').replaceChildren(...(c.exceptions?.length?c.exceptions.map(d=>item('主键 '+d.key+' · '+d.reason+' · 负责人 '+d.owner)):[item(c.comparison_sha256?'未发现差异':'尚未比对')]));
  node('comparison').textContent=c.comparison_sha256?'数据摘要 '+c.comparison_sha256:'';
  node('cleanup').textContent=c.cleanup_draft||'等待所有消费者完成切读并经过观测窗口';
  node('recovery').textContent=c.recovery||'原始脱敏备份 '+c.backup_sha256;
}
async function list(id){
  const contracts=await api(collection);
  node('plans').replaceChildren(...contracts.map(c=>new Option(c.name+' · '+c.id,c.id)));
  if(id)node('plans').value=id;
  const c=contracts.find(c=>c.id===node('plans').value);render(c);
  if(!contracts.length)notice('当前工作区尚无字段迁移');
}
listen(node('login'),'submit',async()=>{
  node('workspace').hidden=true;token=form('login').token.trim();
  const repos=await api('/api/v1/estate/repositories');
  for(const id of ['producer','repos'])node(id).replaceChildren(...repos.map(r=>new Option(r.package+' · '+r.version,r.repository_id)));
  notice('已连接工作区');await list();node('workspace').hidden=false;
});
listen(node('plans'),'change',()=>list(node('plans').value));listen(node('refresh'),'click',()=>list(node('plans').value));
listen(node('create'),'submit',async()=>{
  const d=form('create');const c=await api(collection,'POST',{name:d.name,old_column:d.old,new_column:d.next,migration_repository:node('producer').value,migration_file:d.file,
    consumers:[...node('repos').selectedOptions].map(o=>o.value),metadata:JSON.parse(await d.metadata.text()),masked_rows:JSON.parse(await d.rows.text()),observation_seconds:Number(d.seconds),ascii_target:ascii.checked});
  await list(c.id);notice('已生成五个分阶段变更包');
});
listen(node('observe'),'submit',e=>{const d=form('observe');return change(e.submitter.value,{repository:d.repo,read_mode:d.mode,commit:d.commit,evidence:d.evidence});});
listen(node('prepare'),'click',()=>change('prepare'));listen(node('compare'),'click',()=>change('compare'));
listen(node('assign'),'submit',()=>change('assign',{key:Number(form('assign').key),owner:form('assign').owner}));
listen(node('batch'),'submit',()=>change('batch',{batch_size:Number(form('batch').size)}));
listen(node('rebase'),'submit',()=>change('rebase',{evidence:form('rebase').reason}));
listen(node('write'),'submit',async()=>{const d=form('write');const v=await api(endpoint()+'/client','POST',{client:d.client,key:Number(d.key),value:d.value});node('readback').textContent='另一端回读主键 '+v.key+' · '+(v.value??'NULL');});
listen(node('backup'),'click',async()=>{
  const bytes=JSON.stringify(await api(endpoint()+'/backup'),null,2);
  const url=URL.createObjectURL(new Blob([bytes],{type:'application/json'}));
  const a=document.createElement('a');a.download='backup-'+current.id+'.json';a.href=url;a.click();setTimeout(()=>URL.revokeObjectURL(url),1000);
});
