const fs=require('node:fs');
const path=require('node:path');
const assert=require('node:assert/strict');
async function run() {
  const f=JSON.parse(fs.readFileSync(0,'utf8'));
  const {chromium}=require(f.playwright||'playwright');
  const browser=await chromium.launch({executablePath:f.chrome,headless:true});
  try{
    async function open(width,token){
      const page=await browser.newPage({viewport:{width,height:900}});
      await page.goto(f.origin+'/database.html');
      await page.locator('#login input').fill(token);
      await page.getByRole('button',{name:'连接工作区'}).click();
      await page.locator('#detail').waitFor();
      assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
      return page;
    }
    const desktop=await open(1440,f.owner);
    const data=await (await desktop.request.get(f.origin+'/api/v1/database-contracts/'+f.id,{headers:{Authorization:'Bearer '+f.owner}})).json();
    await desktop.locator('summary').click();
    const form=desktop.locator('#create');
    for(const [k,v] of Object.entries({name:'Desktop rehearsal',old:data.old_column,next:data.new_column,file:data.migration_file,seconds:'2'}))await form.locator('[name='+k+']').fill(v);
    await desktop.locator('#producer').selectOption(data.migration_repository);
    await desktop.locator('#repos').selectOption(data.consumers.map(c=>c.repository));
    await form.locator('[name=ascii]').check();
    for(const [field,object] of Object.entries({metadata:data.metadata,rows:[{key:1,value:'sample'}]}))
      await form.locator('[name='+field+']').setInputFiles({name:field+'.json',mimeType:'application/json',buffer:Buffer.from(JSON.stringify(object))});
    await desktop.getByRole('button',{name:'创建并盘点'}).click();
    await desktop.locator('#title').getByText('Desktop rehearsal').waitFor();
    await desktop.getByRole('button',{name:'批准扩展结构'}).click();
    await desktop.waitForFunction(()=>!document.querySelector('#packages li button')?.textContent.includes('扩展结构'));
    await desktop.screenshot({path:path.join(f.evidence,'desktop-package.png')});
    const mobile=await open(390,f.verifier);
    await mobile.locator('#plans').selectOption(f.id);
    await mobile.waitForFunction(()=>document.querySelector('#cleanup').textContent.includes('DROP COLUMN'));
    await mobile.getByRole('button',{name:'重新核对差异'}).click();
    await mobile.getByText('记录已更新',{exact:true}).waitFor();
    assert((await mobile.locator('#diffs').innerText()).includes('未发现差异'));
    const download=mobile.waitForEvent('download');await mobile.locator('#backup').click();
    const file=await (await download).path();const rows=JSON.parse(fs.readFileSync(file,'utf8'));
    assert.equal(rows.length,100);assert.equal(rows[76].value,'masked-077');
    await mobile.screenshot({path:path.join(f.evidence,'mobile-review.png')});
    console.log(JSON.stringify({desktopWidth:1440,phoneWidth:390,oldRows:rows.length,sourceRow77:rows[76].value,delivery:data.comparison_sha256}));
  }finally{await browser.close();}
}
run().catch(e=>{console.error(e);process.exitCode=1;});
