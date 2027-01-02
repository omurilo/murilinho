const {chromium}=require(process.env.PLAYWRIGHT||'playwright-core');(async()=>{const b=await chromium.launch({channel:'chrome'});const root=process.argv[2];
const shot=async(url,w,h,name,theme,sel)=>{const c=await b.newContext({viewport:{width:w,height:h},deviceScaleFactor:w<500?2:1.5,locale:'pt-BR'});const p=await c.newPage();p.on('pageerror',e=>console.log(name,e.message));await p.addInitScript(t=>{try{localStorage.setItem('murilinho_theme',t)}catch{}},theme);await p.goto(url);await p.waitForTimeout(1500);await (sel?p.locator(sel):p).screenshot({path:root+'/'+name+'.png',omitBackground:true});await c.close()};
const base='http://127.0.0.1:'+(process.env.MURILINHO_DEMO||8790)+'/#';
await shot(base+'overview',1280,860,'visao-geral','dark');await shot(base+'works',1280,900,'trabalhos','dark');await shot(base+'metrics',1280,820,'metricas','dark');
await shot(base+'overview',390,800,'celular-visao','dark');await shot(base+'works',390,800,'celular-trabalhos','dark');
const t=await b.newContext({viewport:{width:1180,height:760},deviceScaleFactor:1,locale:'pt-BR'}),q=await t.newPage();await q.goto(base+'talk');await q.fill('#talkPass','senha-de-teste');await q.click('#talkLogin button');await q.locator('[data-talk]',{hasText:'limpa os'}).click();await q.waitForTimeout(1500);await q.screenshot({path:root+'/conversa-painel.png'});await t.close();
const f='file://'+root+'/slack.html';await shot(f,920,900,'conversa','dark','#conversa');await shot(f,920,900,'aprovacao','dark','#aprovacao');
await b.close()})().catch(e=>{console.error(e.message);process.exit(1)})
