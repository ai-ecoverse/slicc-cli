const timed = (work, ms = 5000) =>
  Promise.race([work, new Promise((resolve) => setTimeout(() => resolve('timeout'), ms))]);

const image = (url) =>
  timed(
    new Promise((resolve) => {
      const img = new Image();
      img.onload = () => resolve('ok');
      img.onerror = () => resolve('error');
      img.src = url;
    })
  );

const script = (url) =>
  timed(
    new Promise((resolve) => {
      const el = document.createElement('script');
      el.onload = () => resolve(globalThis.probeScript === url ? 'ok' : 'loaded-without-running');
      el.onerror = () => resolve('error');
      el.src = url;
      document.head.appendChild(el);
    })
  );

const get = (url, init) =>
  timed(
    fetch(url, init).then(
      async (res) => `${res.status}:${await res.text()}`,
      () => 'error'
    )
  );

const frame = (url) =>
  timed(
    new Promise((resolve) => {
      const el = document.createElement('iframe');
      addEventListener('message', (event) => {
        if (event.source === el.contentWindow) resolve(`ok:${event.data}`);
      });
      el.src = url;
      document.body.appendChild(el);
    })
  );

const storage = () => {
  try {
    return localStorage.getItem('session') ?? '';
  } catch (error) {
    return `error:${error.name}`;
  }
};

const run = async () => {
  const { same, site, cross } = JSON.parse(document.getElementById('hosts').textContent);
  const rows = {
    imgSame: image(`${same}/pixel.gif`),
    imgSite: image(`${site}/pixel.gif`),
    imgCross: image(`${cross}/pixel.gif`),
    imgCrossCorp: image(`${cross}/pixel.gif?corp=cross-origin`),
    imgPrivateSame: image(`${same}/private.gif?need=none_dom`),
    imgPrivateSameLax: image(`${same}/private.gif?need=lax_host`),
    imgPrivateSite: image(`${site}/private.gif?need=none_dom`),
    imgPrivateSiteCorp: image(`${site}/private.gif?need=none_dom&corp=cross-origin`),
    scriptCross: script(`${cross}/probe-script.js`),
    scriptCrossCorp: script(`${cross}/probe-script.js?corp=cross-origin`),
    fetchSame: get(`${same}/whoami`),
    fetchSite: get(`${site}/whoami`, { credentials: 'include' }),
    fetchCross: get(`${cross}/whoami`),
    frameSame: frame(`${same}/inner`),
    frameCross: frame(`${cross}/inner`),
    frameCrossCoep: frame(`${cross}/inner?coep=credentialless&corp=cross-origin`),
  };
  const out = {
    server: JSON.parse(document.getElementById('cookies').textContent),
    doc: document.cookie
      .split(';')
      .map((c) => c.trim().split('=')[0])
      .filter(Boolean)
      .sort()
      .join(','),
    ls: storage(),
    coi: globalThis.crossOriginIsolated,
  };
  for (const [name, work] of Object.entries(rows)) out[name] = await work;
  document.body.dataset.probe = JSON.stringify(out);
};

run();
