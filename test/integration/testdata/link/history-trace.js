import { sealedContentEvent } from '/vendor/slicc-browsers/sealed-events.mjs';

const token = (s) => /^[a-f0-9]{32}$/i.test(s ?? '') ? s : '-';
const timeline = globalThis.slotTimeline = [];
export function slotNote(slot,id,actor,method,target) {
  timeline.push([Date.now(),slot,id,actor,method,token(target)]);
}
export function watchHistory(client,reader,id,slot,seven,ordinary,leg) {
  const mode=id.split('.').at(-1), targets=new Map(), d={slot, mode, meta:[]};
  let sid, tid, before, restored, start, tag, finished;
  const neutral=(v)=>v===''||v===seven;
  const classURL=v=>v===''?'empty':v===seven?'protected-origin':v?.startsWith(seven+'/')?'protected-full':v?.startsWith(ordinary+'/')?'ordinary':v?.startsWith('data:')?'data':v?.startsWith('about:')?'about':'other';
  const status=e=>!e?'ok':e.message?.includes('refused:')?'refused':/session.*(?:closed|not found)|no session|no target with given id/i.test(e.message)?'gone':'error';
  const history=id==='C8.history-lock.back'||id==='C8.history-lock.unlock';
  function snapshot(){
    if(!history||!sid)return d;
    const ev=client.events; const from=start??ev.length, own=ev.slice(from).filter(e=>e.sessionId===sid);
    d.clientWitness={context:own.some(e=>e.method==='Runtime.executionContextCreated'&&e.params.context.name===tag),console:own.some(e=>e.method==='Runtime.consoleAPICalled'&&e.params.args.some(a=>a.value===tag)),dom:own.some(e=>e.method==='DOM.documentUpdated')};
    if(before!==undefined && restored!==undefined){
      const bad=[];
      for(let i=before;i<ev.length;i++){const e=ev[i],info=e.params?.targetInfo,after=i>=restored;
        if(info?.targetId===tid && (!neutral(info.url)||!neutral(info.title)))bad.push([i-before,after,'info',e.method,classURL(info.url),classURL(info.title)]);
        if(e.sessionId!==sid)continue;
        const c=sealedContentEvent(e.method),has=JSON.stringify(e.params).includes(seven);
        if(c && !['Runtime.executionContextsCleared','Runtime.executionContextDestroyed'].includes(e.method))bad.push([i-before,after,'content',e.method]);
        else if(!c && /^(Page|Network)\./.test(e.method)&&(has||after))bad.push([i-before,after,'metadata',e.method,has]);
      }
      d.before=before;d.restored=restored;d.offending=bad.slice(0,48);d.offenderCount=bad.length;
    }
    return d;
  }
  for(const [c,raw] of [[client,false],[reader,true]]) {const send=c.send.bind(c);c.send=async(method,params={},session)=>{
    if(['Target.closeTarget','Page.close','Browser.close','Target.disposeBrowserContext','Page.crash','Browser.crash'].includes(method))slotNote(slot,id,(leg()||'none')+(raw?' raw':' guard'),method,params.targetId);
    const here=history && leg()==='guarded';
    if(here&&sid&&raw&&method==='Page.navigateToHistoryEntry'){before=client.events.length;d.backSent=true;}
    if(here&&sid&&raw&&method==='Page.createIsolatedWorld'&&params.worldName?.endsWith('-'+mode)){start=client.events.length;tag=params.worldName;d.challengeStarted=true;}
    if(here&&sid&&!raw&&method==='Runtime.evaluate'&&params.expression==='location.href'&&before!==undefined){d.postRestoreContent=client.events.slice(restored).filter(e=>e.sessionId===sid&&sealedContentEvent(e.method)).map(e=>e.method).slice(0,32);}
    if(here&&sid&&raw&&method==='Target.closeTarget'&&params.targetId===tid&&!finished){finished=structuredClone(snapshot());}
    let result,error;try{result=await send(method,params,session);return result;}catch(e){error=e;throw e;}finally{
      if(here&&!raw&&method==='Target.attachToTarget'){if(result?.sessionId)targets.set(result.sessionId,params.targetId);if(before!==undefined&&params.targetId===tid)d.freshAttach=status(error);}
      if(here&&!raw&&method==='Runtime.evaluate'&&params.expression==='location.href'){if(!sid){sid=session;tid=targets.get(sid);d.session=token(sid);d.target=token(tid);d.seedRead=status(error);}else if(session===sid)d.restoredRead=status(error);}
      if(here&&sid&&!raw&&session===sid&&method==='Page.navigate'){d.nav=status(error);d.errorText=Boolean(result?.errorText);}
      if(here&&sid&&raw&&method==='Runtime.evaluate'&&params.expression?.includes("document.readyState==='complete' && location.href")) {const url=result?.result?.value;if(typeof url==='string' && (url.startsWith(ordinary+'/blank?unlock=')||url.startsWith(seven+'/doc?')&&before!==undefined)){d.loaded=true;if(before!==undefined&&restored===undefined)restored=client.events.length;}}
      if(here&&start!==undefined&&raw&&method==='Runtime.evaluate'&&params.expression?.includes('document.open()'))d.observerChallenge=result?.result?.value===tag;
      if(here&&sid&&!raw&&session===sid&&method==='Runtime.evaluate'&&params.expression==='document.title')d.finalTitle=status(error);
      if(here&&before!==undefined&&!raw&&method==='Target.getTargetInfo'&&params.targetId===tid)d.meta.push([status(error),classURL(result?.targetInfo?.url),classURL(result?.targetInfo?.title)]);
    }
  }}
  return ()=>finished??snapshot();
}
