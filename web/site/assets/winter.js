/* A seasonal layer only: no wallet, pool, mining or navigation logic is changed. */
(() => {
  'use strict';
  const KEY='hackme.winter.snow.2027';
  const reduced=matchMedia('(prefers-reduced-motion: reduce)');
  let snowOn=true;
  try{snowOn=localStorage.getItem(KEY)!=='off';}catch{}
  const svg=(name)=>`<svg class="ws-icon" aria-hidden="true"><use href="#ws-${name}"></use></svg>`;
  document.body.classList.add('ws-winter');
  document.body.insertAdjacentHTML('afterbegin',`<svg width="0" height="0" style="position:absolute;pointer-events:none" aria-hidden="true"><defs><symbol id="ws-snowflake" viewBox="0 0 24 24"><path d="M12 2v20M3.34 7l17.32 10M3.34 17 20.66 7M9 4l3 3 3-3M9 20l3-3 3 3M3.6 10.4l4.1-1.1-1.1-4.1M20.4 13.6l-4.1 1.1 1.1 4.1M6.6 18.8l1.1-4.1-4.1-1.1M17.4 5.2l-1.1 4.1 4.1 1.1"/></symbol><symbol id="ws-star" viewBox="0 0 24 24"><path d="m12 3 2.5 6.5L21 12l-6.5 2.5L12 21l-2.5-6.5L3 12l6.5-2.5L12 3Z"/></symbol><symbol id="ws-people" viewBox="0 0 24 24"><circle cx="9" cy="8" r="3"/><path d="M3 21v-3a6 6 0 0 1 12 0v3M16 4a3 3 0 0 1 0 6M17 14a5 5 0 0 1 4 5v2"/></symbol><symbol id="ws-calendar" viewBox="0 0 24 24"><rect x="3" y="5" width="18" height="16" rx="2"/><path d="M7 3v4M17 3v4M3 10h18M7 14h2M12 14h2M7 17h2"/></symbol><symbol id="ws-code" viewBox="0 0 24 24"><path d="m8 6-6 6 6 6M16 6l6 6-6 6M14 3l-4 18"/></symbol><symbol id="ws-note" viewBox="0 0 24 24"><path d="M14 2H4v20h16V8l-6-6ZM14 2v6h6M8 12h8M8 16h6"/></symbol><symbol id="ws-check" viewBox="0 0 24 24"><path d="m5 12 4 4L19 6"/></symbol><symbol id="ws-close" viewBox="0 0 24 24"><path d="m6 6 12 12M6 18 18 6"/></symbol><symbol id="ws-download" viewBox="0 0 24 24"><path d="M12 3v12m-4-4 4 4 4-4M4 16v5h16v-5"/></symbol></defs></svg>`);
  const hero=document.querySelector('.home-hero');
  if(hero){
    const frost=document.createElement('div');frost.className='ws-frost-edge';frost.setAttribute('aria-hidden','true');hero.append(frost);
    const brand=hero.querySelector('.hs-brand');
    if(brand){const tag=document.createElement('span');tag.className='ws-brand-tag';tag.innerHTML=svg('snowflake')+'<span>WINTER ’27</span>';tag.setAttribute('aria-label','Winter 2027');brand.append(tag);}
    const branch=document.createElementNS('http://www.w3.org/2000/svg','svg');branch.setAttribute('viewBox','0 0 190 175');branch.setAttribute('class','ws-branch');branch.setAttribute('aria-hidden','true');
    let needles='';for(let i=0;i<11;i++){let x=26+i*12,y=13+i*5.4;needles+=`<path d="M${x} ${y}l-19 -${11+i%3*2}M${x} ${y}l-5 -${19+i%4}M${x} ${y}l-19 ${4+i%3*3}M${x} ${y}l-9 ${17+i%4}"/>`;}
    branch.innerHTML=`<g class="ws-pine"><path class="ws-pine-main" d="M178 79C134 66 69 27 8 6"/>${needles}<path d="M111 46v48M108 94h6v5h-6z"/><path class="ws-ornament" d="m111 99 17 10v20l-17 10-17-10v-20l17-10Z"/><path class="ws-ornament-detail" d="M105 111v16M117 111v16M105 119h12"/><circle class="ws-light" cx="40" cy="19" r="1.8"/><circle class="ws-light" cx="81" cy="38" r="1.4"/><circle class="ws-light" cx="143" cy="65" r="1.7"/><path d="m162 105 1.5 4 4 1.5-4 1.5-1.5 4-1.5-4-4-1.5 4-1.5 1.5-4M55 92v12M49 98h12M51 94l8 8M59 94l-8 8" opacity=".65"/></g>`;
    hero.append(branch);
  }
  const sky=document.createElement('div');sky.className='ws-sky';sky.setAttribute('aria-hidden','true');document.body.prepend(sky);
  const field=document.createElement('div');field.className='ws-snow-field';field.setAttribute('aria-hidden','true');
  for(let i=0;i<22;i++){const s=document.createElement('span');const crystal=i%5===0;s.textContent=crystal?'❄':'·';s.className=i%2?'ws-drift-b':'ws-drift-a';s.style.left=(3+Math.random()*94)+'%';s.style.animationDuration=(crystal?20:14)+Math.random()*(crystal?8:10)+'s';s.style.animationDelay=(-Math.random()*22)+'s';s.style.fontSize=(crystal?15+Math.random()*6:7+Math.random()*4)+'px';s.style.opacity=String(crystal?.5+Math.random()*.28:.4+Math.random()*.28);field.append(s);}
  document.body.append(field);
  const canvas=document.createElement('canvas');canvas.id='ws-snow-canvas';canvas.setAttribute('aria-hidden','true');document.body.append(canvas);
  const ctx=canvas.getContext('2d',{alpha:true});let width=0,height=0,flakes=[],raf=0,last=0;
  function spawn(anywhere){const roll=Math.random();const near=roll>.82;const mid=roll>.4;const r=near?2.1+Math.random()*1.35:mid?1+Math.random()*.85:.45+Math.random()*.5;return{x:Math.random()*width,y:anywhere?Math.random()*height:-8,r,s:near?.62+Math.random()*.3:mid?.32+Math.random()*.18:.14+Math.random()*.1,a:near?.62+Math.random()*.28:.24+Math.random()*.3,drift:(Math.random()-.5)*(near?.18:.09),phase:Math.random()*Math.PI*2,spin:(Math.random()-.5)*.012,rot:Math.random()*Math.PI,kind:near&&Math.random()<.55?'flake':'dot'};}
  function resize(){if(!ctx)return;const dpr=Math.min(devicePixelRatio||1,1.25);width=innerWidth;height=innerHeight;canvas.width=Math.round(width*dpr);canvas.height=Math.round(height*dpr);ctx.setTransform(dpr,0,0,dpr,0,0);const count=Math.round(Math.min(170,Math.max(72,width/8)));flakes=Array.from({length:count},()=>spawn(true));}
  function paint(f){if(f.kind==='dot'){ctx.beginPath();ctx.fillStyle=`rgba(232,244,252,${f.a})`;ctx.arc(f.x,f.y,f.r,0,Math.PI*2);ctx.fill();return;}ctx.save();ctx.translate(f.x,f.y);ctx.rotate(f.rot);ctx.strokeStyle=`rgba(240,249,255,${f.a})`;ctx.lineWidth=.7;ctx.beginPath();for(let i=0;i<6;i++){const a=i*Math.PI/3;ctx.moveTo(0,0);ctx.lineTo(Math.cos(a)*f.r*1.7,Math.sin(a)*f.r*1.7);}ctx.stroke();ctx.restore();}
  function draw(time){if(!ctx||!snowOn||reduced.matches||document.hidden){raf=0;canvas.dataset.running='false';return;}raf=requestAnimationFrame(draw);const dt=Math.min(Math.max((time-(last||time))/16.67,0),1.35);last=time;const gust=Math.sin(time*.00011)*.22;ctx.clearRect(0,0,width,height);for(const f of flakes){f.phase+=.012*dt;f.rot+=f.spin*dt;f.y+=f.s*dt;f.x+=(f.drift+Math.sin(f.phase)*f.r*.06+gust)*dt;if(f.y>height+6){f.y=-6;f.x=Math.random()*width;}if(f.x>width+6)f.x=-6;if(f.x<-6)f.x=width+6;paint(f);}}
  function applySnow(){if(raf){cancelAnimationFrame(raf);raf=0;}ctx?.clearRect(0,0,width,height);const on=snowOn&&!reduced.matches;canvas.dataset.running=String(on&&!document.hidden);field.hidden=!on;document.querySelectorAll('[data-ws-snow]').forEach(b=>{b.setAttribute('aria-pressed',String(on));b.setAttribute('aria-label',on?'Turn snow off':'Turn snow on');b.disabled=reduced.matches;b.title=reduced.matches?'Snow is off because reduced motion is enabled':'Snow';});document.querySelectorAll('[data-ws-snow-label]').forEach(e=>e.textContent=on?'Snow on':'Snow off');if(on&&!document.hidden&&ctx){last=0;raf=requestAnimationFrame(draw);}}
  resize();applySnow();addEventListener('resize',()=>{resize();applySnow();},{passive:true});document.addEventListener('visibilitychange',applySnow);reduced.addEventListener('change',applySnow);
  document.querySelectorAll('[data-ws-snow]').forEach(b=>b.addEventListener('click',()=>{if(reduced.matches)return;snowOn=!snowOn;try{localStorage.setItem(KEY,snowOn?'on':'off');}catch{}applySnow();}));
  const events=[
    {id:'opening',date:'2026-12-05',title:'Targets go live',category:'Season opening',month:'dec',icon:'snowflake',description:'Twelve targets open at once, taken from the ranked queue the pool already works from. Each one is published with its entry point and its score. Take one, place a Dig or Hunt on it, and the pool runs it for the season. First reproducible crash on a target takes that target\u2019s first blood.'},
    {id:'community',date:'2026-12-24',title:'Open bench',category:'Community',month:'dec',icon:'people',description:'One target taken end to end in the open: the build, the corpus, the first crash triage, and writing the report a maintainer will actually accept. Questions answered as they come. The evening the platform stops being a black box.'},
    {id:'recap',date:'2026-12-28',title:'The year, in numbers',category:'Network stories',month:'dec',icon:'note',description:'The real ones: chain height, supply, signed checkpoints, every security report accepted this year and what it was paid, what broke and what got fixed. No marketing figures.'},
    {id:'newyear',date:'2027-01-01',title:'Hello, 2027',category:'New Year',month:'jan',icon:'star',description:'A winter badge for everyone who landed a verified result, tied to the wallet that earned it. Mid-season standings go up the same night: which targets have fallen, which are still untouched.'},
    {id:'next',date:'2027-01-05',title:'Looking ahead',category:'Next chapter',month:'jan',icon:'code',description:'The road to 1.0 in the open, then the floor goes to the community: what to fix, what to build, what to fuzz next. Accepted ideas are logged as issues with the author named.'},
    {id:'closing',date:'2027-01-10',title:'Season wrap-up',category:'Winter finale',month:'jan',icon:'check',description:'Payouts published with their transaction ids. Findings land in the security hall. Upstream reports filed with the finder as the author and HackMe credited as the infrastructure that found it.'},
  ];
  const esc=(v)=>String(v).replace(/[&<>"']/g,(c)=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const envelopes=[
    {name:"Bring something we didn't ask for",total:"1,000 HMC",lead:"500 wildcard + 200 x 2 + 100",copy:"For people who write code but do not hunt bugs. Half this season pays for finding crashes; this envelope pays for building the thing that was missing. Each award has its own bar, so nobody has to guess in January. 500 HMC, awarded once at the wrap-up, to the single contribution that changes what HackMe can do: a client in a language we do not have, an exporter that puts pool or chain data where you already look, a dashboard for your own repository's runs, a bot, a plugin for an editor or a CI we do not support. It does not have to live in our repository - it has to exist, be public, and work for somebody other than you. 200 HMC each for up to two pull requests we merge that add a real capability or a measurable improvement: merged means merged into our main branch. 100 HMC for hackme-fuzz-action running as a live CI gate in a public repository - live means we can see it run on a real commit, not a copied config. No brief and no checklist, because a checklist would only describe what we already thought of.",featured:true},
    {name:"First blood",total:"1,200 HMC",lead:"200 HMC x 3 held + 75 HMC x 7 untested",copy:"The first reproducible crash, leak or assert on a target, with an input that reproduces it. One per target. Priced on evidence rather than a flat guess: cfgpack, lz4 and cmp have each taken around 20 million iterations of our own nightly runs without giving up a finding, so they pay 200. Targets our rotate has never run pay 75, because we claim to know nothing about them. libucl and wren are off the list because we already found a family in house, and paying first blood for those would be paying for something we already have. A verified result on either still counts under Everyone who plays."},
    {name:"A faster miner",total:"800 HMC",lead:"400 HMC at 10%, 400 more at 25%",copy:"A measurable speedup in the PoH search, shown on blake3bench and reproduced by us on the same hardware. 400 HMC for 10% or better, another 400 at 25% or better. The 40% tier is gone: we spent a day on this kernel ourselves and four of five attempts measured flat, because the vendor compiler was already doing them. The 13% that did land came from build flags, and those are merged already — so the easy part of this lane is gone, and pricing it as if it were still there would be dishonest. Read how it is measured before you start: the bench used to inflate its own numbers by up to 40x and now reports what it actually scanned."},
    {name:"A new target",total:"1,200 HMC",lead:"200 HMC x 6",copy:"A fuzz harness for a library nobody here has touched, with a build, an entry point and a seed corpus the pool can run. It joins the queue permanently and keeps finding bugs long after the season closes."},
    {name:"Accepted upstream",total:"800 HMC",lead:"200 HMC x 4",copy:"Paid when a maintainer acknowledges the report or lands a patch. The hardest part of the job and the part most people skip, so it pays the most per head. An acknowledgement that arrives after the season closes still counts, up to 2027-01-31, as long as the report went out inside the window — a maintainer's holiday is not the participant's fault."},
    {name:"Everyone who plays",total:"600 HMC",lead:"20 HMC each, up to 30",copy:"One verified result of any kind, up to thirty people: a crash, a harness, a defect report, a clean run with a coverage report. Twice what the security hall pays for a Low or Medium finding, because turning up for a season should beat filing the report you would have filed anyway."},
    {name:"The storage lane",total:"400 HMC",lead:"100 HMC x 4",copy:"HMS proof-of-storage is prelaunch and nobody outside this project has ever run it. Bring up hmscoordinator and workerstorage on your own machine and file what breaks, with the steps to reproduce it."},
  ];
  const targets=[
    {id:'duktape',repo:'svaarala/duktape',entry:'duk_pcompile',score:210},
    {id:'cfgpack',repo:'Arsievert/cfgpack',entry:'msgpack decode',score:200},
    {id:'redisx',repo:'Sigmyne/redisx',entry:'RESP parse',score:190},
    {id:'xchange',repo:'Sigmyne/xchange',entry:'xjsonParseString',score:190},
    {id:'libucl',repo:'vstakhov/libucl',entry:'ucl_parser',score:175},
    {id:'wren',repo:'wren-lang/wren',entry:'wrenInterpret VM',score:175},
    {id:'lz4',repo:'lz4/lz4',entry:'LZ4_decompress_safe',score:170},
    {id:'miniz',repo:'richgel999/miniz',entry:'mz_uncompress / tinfl',score:170},
    {id:'oniguruma',repo:'kkos/oniguruma',entry:'onig_match',score:170},
    {id:'pcre2',repo:'PCRE2Project/pcre2',entry:'pcre2_compile / match',score:170},
    {id:'zlib',repo:'madler/zlib',entry:'inflate / uncompress',score:170},
    {id:'cmp',repo:'camgunz/cmp',entry:'msgpack read_object',score:165},
  ];
  function renderSeason(){
    renderEnvelopes(envelopes);
    renderTargets(targets);
  }
  // The badge text is the only thing the season file drives. If the fetch fails the
  // built-in list still renders every target as open, so a bad edit or a missing file
  // cannot blank the board — it can only make it stale, which is visible.
  function renderEnvelopes(rows){
    const box=document.querySelector('[data-ws-envelopes]');
    if(!box)return;
    box.innerHTML=rows.map((e)=>`<article class="ws-envelope${e.featured?' ws-featured':''}">${e.featured?'<span class="ws-envelope-flag">Open brief</span>':''}<header><h3>${esc(e.name)}</h3><span class="ws-envelope-total">${esc(e.total)}</span></header><p class="ws-envelope-lead">${esc(e.lead)}</p><p class="ws-envelope-copy">${esc(e.copy)}</p></article>`).join('');
  }
  function renderTargets(rows){
    const list=document.querySelector('[data-ws-targets]');
    if(!list)return;
    list.innerHTML=rows.map((t)=>{
      const fb=t.first_blood;
      // Price from the data, not hardcoded: targets are priced on how long
      // our own nightly runs have failed to crack them.
      const open=(typeof t.bounty_hmc==='number'?t.bounty_hmc:100)+' HMC open';
      const badge=fb==='house'
        ?`<span class="ws-target-blood ws-claimed" title="${esc(t.first_blood_note||'Found in house before the season.')}">found in house</span>`
        :fb
          ?`<span class="ws-target-blood ws-claimed">taken${fb.by?' \u00b7 '+esc(fb.by):''}</span>`
          :`<span class="ws-target-blood" title="${esc(t.tier_note||'')}">${esc(open)}</span>`;
      return`<li class="ws-target${fb?' ws-target-done':''}"><a href="https://github.com/${esc(t.repo)}" rel="noopener noreferrer nofollow" target="_blank"><span class="ws-target-id">${esc(t.id)}</span><span class="ws-target-entry">${esc(t.entry)}</span><span class="ws-target-score" title="Queue score">score ${esc(t.score)}</span>${badge}</a></li>`;
    }).join('');
  }
  // Dates live in the season file. The pages ship the same values as static text
  // so the ribbon still reads correctly with JS off or the fetch down, but when the
  // file loads it wins - otherwise an operator moving the season has to remember
  // four hand-written strings across three pages, which is how this drifted before.
  const WS_SHORT={'01':'Jan','02':'Feb','03':'Mar','04':'Apr','05':'May','06':'Jun','07':'Jul','08':'Aug','09':'Sep','10':'Oct','11':'Nov','12':'Dec'};
  const WS_LONG={'01':'January','02':'February','03':'March','04':'April','05':'May','06':'June','07':'July','08':'August','09':'September','10':'October','11':'November','12':'December'};
  function wsDatePart(iso,names){
    const m=/^(\d{4})-(\d{2})-(\d{2})$/.exec(String(iso||''));
    if(!m||!names[m[2]])return null;
    return String(Number(m[3]))+' '+names[m[2]];
  }
  function applySeasonDates(opens,closes){
    const sh=[wsDatePart(opens,WS_SHORT),wsDatePart(closes,WS_SHORT)];
    const lg=[wsDatePart(opens,WS_LONG),wsDatePart(closes,WS_LONG)];
    if(sh[0]&&sh[1])document.querySelectorAll('[data-ws-season-dates]').forEach((el)=>{el.textContent=sh[0]+' \u2014 '+sh[1];});
    if(lg[0]&&lg[1])document.querySelectorAll('[data-ws-season-range]').forEach((el)=>{el.textContent=lg[0]+' \u2013 '+lg[1];});
  }
  function loadSeason(){
    fetch('./assets/season-frost-27.json',{cache:'no-store'})
      .then(r=>r.ok?r.json():Promise.reject(new Error('HTTP '+r.status)))
      .then(d=>{
        if(!d)return;
        applySeasonDates(d.opens,d.closes);
        // The opening card is the season's first date; keep it on the file's value.
        if(/^\d{4}-\d{2}-\d{2}$/.test(String(d.opens||''))){
          const ev=events.find((e)=>e.id==='opening');
          if(ev&&ev.date!==d.opens){ev.date=d.opens;ev.month=d.opens.slice(5,7)==='12'?'dec':'jan';renderEvents();}
        }
        if(Array.isArray(d.targets)&&d.targets.length)renderTargets(d.targets);
        if(Array.isArray(d.envelopes)&&d.envelopes.length){
          renderEnvelopes(d.envelopes.map(e=>({name:e.name,total:Number(e.budget_hmc).toLocaleString('en-US')+' HMC',lead:e.rate,copy:e.copy,featured:!!e.featured})));
        }
        const cap=document.querySelector('[data-ws-ceiling]');
        if(cap&&d.ceiling_hmc)cap.textContent=Number(d.ceiling_hmc).toLocaleString('en-US');
      })
      .catch(()=>{});
  }
  let selectedMonth='all';
  const grid=document.querySelector('[data-ws-events]');
  function renderEvents(){if(!grid)return;const sel=events.filter(e=>selectedMonth==='all'||e.month===selectedMonth);grid.dataset.count=String(sel.length);grid.innerHTML=sel.map(e=>{const[,m,d]=e.date.split('-');const long=m==='12'?'December 2026':'January 2027';return`<button class="ws-event" type="button" data-ws-event="${e.id}" aria-label="${esc(e.title)}, ${d} ${long}"><span class="ws-event-icon">${svg(e.icon)}</span><time datetime="${e.date}"><span class="ws-event-day">${d}</span><span class="ws-event-month">${m==='12'?'DEC':'JAN'}</span></time><strong>${esc(e.title)}</strong><span class="ws-event-category">${esc(e.category)}</span></button>`;}).join('');document.querySelectorAll('[data-ws-month]').forEach(b=>b.setAttribute('aria-pressed',String(b.dataset.wsMonth===selectedMonth)));}
  const MONTHS={'12':'December 2026','01':'January 2027'};
  function fullDate(iso){const[,m,d]=iso.split('-');return`${String(Number(d))} ${MONTHS[m]||''}`.trim();}
  function closeDialog(){const dialog=document.querySelector('.ws-dialog');if(dialog){dialog.close();dialog.remove();}}
  function openEvent(id){const event=events.find(e=>e.id===id);if(!event)return;const opener=document.activeElement;closeDialog();const d=document.createElement('dialog');d.className='ws-dialog';d.setAttribute('aria-labelledby','ws-event-title');d.innerHTML=`<button class="ws-close" type="button" data-ws-close aria-label="Close event">${svg('close')}</button><p class="ws-dialog-category">${svg(event.icon)}${esc(event.category.toUpperCase())}</p><h2 id="ws-event-title">${esc(event.title)}</h2><p class="ws-dialog-date"><time datetime="${event.date}">${fullDate(event.date)}</time></p><p class="ws-dialog-description">${esc(event.description)}</p><div class="ws-dialog-actions"><button class="ws-dialog-action" type="button" data-ws-close>Close</button></div>`;d.addEventListener('close',()=>{d.remove();if(opener instanceof HTMLElement&&opener.isConnected)opener.focus({preventScroll:true});},{once:true});d.addEventListener('click',e=>{if(e.target===d){const r=d.getBoundingClientRect();if(e.clientX<r.left||e.clientX>r.right||e.clientY<r.top||e.clientY>r.bottom)closeDialog();}});document.body.append(d);d.showModal();}
  document.addEventListener('click',e=>{const b=e.target.closest('button');if(!b)return;if(b.hasAttribute('data-ws-month')){selectedMonth=b.dataset.wsMonth;renderEvents();}else if(b.hasAttribute('data-ws-event'))openEvent(b.dataset.wsEvent);else if(b.hasAttribute('data-ws-close'))closeDialog();});
  renderEvents();
  renderSeason();
  loadSeason();
})();
