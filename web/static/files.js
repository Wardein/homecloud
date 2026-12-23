// Uploads: in Abschnitten, nacheinander und nach einem Abbruch fortsetzbar.
(() => {
  const CHUNK = 32 * 1024 * 1024;
  const RETRIES = 8;
  const panel = document.getElementById('uploads');
  const queue = [];
  let current = null;

  const listing = () => document.getElementById('listing');
  const canUpload = () => listing()?.hasAttribute('data-writable');
  const wait = (ms) => new Promise((done) => setTimeout(done, ms));

  // Fehler, bei denen ein neuer Versuch hilft, haben retry = true.
  function request(job, method, url, body, headers = {}, progress) {
    return new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      xhr.open(method, url);
      // HX-Request: Bei abgelaufener Anmeldung kommt 401 statt der Login-Seite.
      const all = {'X-CSRF-Token': document.body.dataset.csrf, 'HX-Request': 'true', ...headers};
      for (const name in all) xhr.setRequestHeader(name, all[name]);
      const fail = (message, retry) => reject(Object.assign(new Error(message), {retry}));
      if (progress) xhr.upload.onprogress = (event) => progress(event.loaded);
      xhr.onerror = () => fail('Server nicht erreichbar.', true);
      xhr.onabort = () => fail('Abgebrochen.', false);
      xhr.onload = () => {
        if (xhr.status === 401) return fail('Bitte neu anmelden.', false);
        if (xhr.status >= 400) return fail(xhr.responseText.trim() || 'Interner Fehler', xhr.status === 409);
        resolve(xhr.status === 204 ? null : JSON.parse(xhr.responseText));
      };
      job.xhr = xhr;
      xhr.send(body);
    });
  }

  async function transfer(job) {
    const {file} = job;
    for (let failures = 0; ;) {
      try {
        let state = await request(job, 'POST', '/files/uploads', JSON.stringify({
          dir: job.dir, name: file.name, size: file.size, modified: file.lastModified,
        }), {'Content-Type': 'application/json'});
        job.id = state.id;
        while (!state.path) {
          if (job.cancelled) return;
          const {offset} = state;
          show(job, offset);
          state = await request(job, 'PATCH', `/files/uploads/${job.id}`, file.slice(offset, offset + CHUNK),
            {'Upload-Offset': offset, 'Content-Type': 'application/octet-stream'},
            (loaded) => show(job, offset + loaded));
          failures = 0;
        }
        finish(job, state.path);
        return;
      } catch (error) {
        if (job.cancelled) return;
        if (!error.retry || ++failures > RETRIES) {
          stop(job, error.message);
          return;
        }
        job.text.textContent = 'Verbindung unterbrochen, neuer Versuch …';
        await wait(Math.min(30000, 1000 * 2 ** (failures - 1)));
      }
    }
  }

  function show(job, bytes) {
    const percent = job.file.size ? Math.floor(bytes / job.file.size * 100) : 100;
    job.bar.value = percent;
    job.text.textContent = percent < 100 ? `${percent} %` : 'Wird gespeichert …';
  }

  function finish(job, path) {
    const name = path.split('/').pop();
    job.done = true;
    job.bar.remove();
    job.button.remove();
    job.text.textContent = name === job.file.name ? 'Fertig' : `Fertig, gespeichert als „${name}“`;
    if (listing()?.dataset.dir === job.dir && !listing().querySelector('input[name="path"]:checked')) {
      htmx.ajax('GET', `/files/list?dir=${encodeURIComponent(job.dir)}`, {target: '#files'});
    }
  }

  function stop(job, message) {
    job.failed = true;
    job.text.textContent = message;
    job.text.className = 'error';
    job.button.textContent = 'Fortsetzen';
  }

  async function run() {
    if (current) return;
    while ((current = queue.shift())) {
      if (!current.cancelled) await transfer(current);
    }
  }

  function start(job) {
    job.failed = false;
    job.text.className = 'hint';
    job.text.textContent = 'Wartet …';
    job.button.textContent = 'Abbrechen';
    queue.push(job);
    run();
  }

  function cancel(job) {
    job.cancelled = true;
    job.xhr?.abort();
    job.row.remove();
    panel.hidden = !panel.childElementCount;
    // Kurz warten, bis der Server die abgebrochene Verbindung bemerkt hat
    if (job.id) wait(1000).then(() => request({}, 'DELETE', `/files/uploads/${job.id}`)).catch(() => {});
  }

  function add(file, dir) {
    const row = document.createElement('div');
    row.className = 'upload';
    const name = document.createElement('span');
    name.className = 'name';
    name.textContent = file.name;
    const bar = document.createElement('progress');
    bar.max = 100;
    bar.value = 0;
    bar.setAttribute('aria-label', file.name);
    const text = document.createElement('span');
    text.setAttribute('role', 'status');
    const button = document.createElement('button');
    button.type = 'button';
    row.append(name, text, button, bar);
    panel.append(row);
    panel.hidden = false;
    const job = {file, dir, row, bar, text, button};
    button.addEventListener('click', () => (job.failed ? start(job) : cancel(job)));
    start(job);
  }

  document.addEventListener('change', (event) => {
    if (event.target.id !== 'upload') return;
    for (const file of event.target.files) add(file, listing().dataset.dir);
    event.target.value = '';
  });

  // Den Knopf zum Auswählen auch per Tastatur bedienen
  document.addEventListener('keydown', (event) => {
    if ((event.key === 'Enter' || event.key === ' ') && event.target.matches('label.button')) {
      event.preventDefault();
      event.target.click();
    }
  });

  const hasFiles = (event) => event.dataTransfer?.types.includes('Files');
  document.addEventListener('dragover', (event) => {
    if (!hasFiles(event)) return;
    event.preventDefault(); // sonst öffnete der Browser die Datei
    event.dataTransfer.dropEffect = canUpload() ? 'copy' : 'none';
    document.body.classList.toggle('dropping', canUpload());
  });
  document.addEventListener('dragleave', (event) => {
    if (!event.relatedTarget) document.body.classList.remove('dropping');
  });
  document.addEventListener('drop', (event) => {
    if (!hasFiles(event)) return;
    event.preventDefault();
    document.body.classList.remove('dropping');
    if (!canUpload()) return;
    const {dir} = listing().dataset;
    let folders = false;
    for (const item of event.dataTransfer.items) {
      if (item.webkitGetAsEntry?.()?.isDirectory) folders = true;
      else if (item.kind === 'file') add(item.getAsFile(), dir);
    }
    if (folders) alert('Ganze Ordner lassen sich hier nicht hochladen. Leg den Ordner an und zieh die Dateien hinein, oder nutze das Netzlaufwerk.');
  });

  window.addEventListener('beforeunload', (event) => {
    if (current) event.preventDefault();
  });
})();
