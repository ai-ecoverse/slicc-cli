import assert from 'node:assert/strict';
import { WebSocket } from 'ws';
import { SocketClient } from './link/observer.js';

globalThis.WebSocket = WebSocket;
const [endpoint, direct, base] = process.argv.slice(2);
const { webSocketDebuggerUrl } = await (await fetch(direct + '/json/version')).json();
const reader = await SocketClient.open(webSocketDebuggerUrl);
const client = await SocketClient.open(endpoint);
reader.callTimeout = client.callTimeout = 12000;
client.on(e => { if (e.method === 'Debugger.paused') client.send('Debugger.resume', {}, e.sessionId).catch(() => {}); });
const samples = [];
try {
  for (const kind of ['classic', 'module', 'handler', 'javascript']) {
    const url = base + '/' + kind;
    const { targetId } = await client.send('Target.createTarget', { url:base+'/start' });
    try {
      const {sessionId:raw} = await reader.send('Target.attachToTarget',{targetId,flatten:true});
      const {sessionId:sid} = await client.send('Target.attachToTarget',{targetId,flatten:true});
      const r=(m,p)=>reader.send(m,p,raw), c=(m,p)=>client.send(m,p,sid);
      for (const name of ['Page','Runtime','Network','Debugger']) await r(name+'.enable');
      for (const name of ['Page','Runtime']) await c(name+'.enable');
      const from=reader.events.length;
      await r('Page.navigate',{url});
      await reader.waitEvent(e=>e.sessionId===raw && e.method==='Page.frameNavigated' && e.params.frame.url===url);
      await reader.waitEvent(e=>e.sessionId===raw && e.method==='Page.loadEventFired' && reader.events.indexOf(e)>=from);
      assert.equal((await r('Runtime.evaluate',{expression:'location.href',returnByValue:true})).result.value,url);
      await c('Debugger.enable');await c('Profiler.enable');await c('Profiler.startPreciseCoverage',{callCount:true,detailed:true});
      const start=client.events.length;
      if (kind==='classic' || kind==='module') {
        await r('Runtime.evaluate',{expression:'setTimeout(fire,0);true'});
      } else {
        for (const type of ['mousePressed','mouseReleased']) await r('Input.dispatchMouseEvent',{type,button:'left',x:20,y:20,clickCount:1});
      }
      const pause=await reader.waitEvent(e=>e.sessionId===raw && e.method==='Debugger.paused');
      await reader.waitEvent(e=>e.sessionId===raw && e.method==='Debugger.resumed');
      assert.equal((await r('Runtime.evaluate',{expression:'globalThis.done',returnByValue:true})).result.value,true);
      const id=pause.params.callFrames[0].location.scriptId;
      const native=reader.events.find(e=>e.sessionId===raw && e.method==='Debugger.scriptParsed' && e.params.scriptId===id);
      assert.ok(native);
      const row=(await c('Profiler.takePreciseCoverage')).result.find(e=>e.scriptId===id);
      const shown=client.events.slice(start).filter(e=>e.sessionId===sid);
      const classify=v=>v===url?'document':v===''?'empty':v===undefined?'absent':new URL(v,url).protocol;
      const sample={kind,embedder:classify(native.params.embedderName),url:classify(native.params.url),parsed:shown.some(e=>e.method==='Debugger.scriptParsed'&&e.params.scriptId===id),paused:shown.some(e=>e.method==='Debugger.paused'&&e.params.callFrames[0].location.scriptId===id),used:!!row?.functions.some(f=>f.ranges.some(r=>r.count>0))};
      console.log('INLINE',JSON.stringify(sample));samples.push(sample);
      await c('Profiler.stopPreciseCoverage');await c('Debugger.disable');
    } finally {await reader.send('Target.closeTarget',{targetId});}
  }
} finally {reader.close();client.close();}
assert.deepEqual(samples, ['classic', 'module', 'handler', 'javascript'].map(kind => {
  const name = kind === 'javascript' ? 'empty' : 'document';
  return {kind, embedder:name, url:name, parsed:true, paused:true, used:kind !== 'javascript'};
}));
