// Notizen: automatisch speichern, Haken anklicken, Text formatieren.
(() => {
  const SAVE_DELAY = 800; // ms nach dem letzten Tastendruck

  // ---- Speichern ----------------------------------------------------------

  const states = new WeakMap(); // je .note-card

  function stateOf(card) {
    let state = states.get(card);
    if (!state) {
      state = {queue: Promise.resolve(true), waiting: 0, failed: false, timer: 0, saved: null, changed: false};
      if (card.matches('form')) {
        const {title, body} = card.elements;
        state.saved = {title: title.defaultValue, body: body.defaultValue};
      }
      states.set(card, state);
    }
    return state;
  }

  function showState(card, text, isError = false) {
    const element = card.querySelector('.save-state');
    element.textContent = text;
    element.classList.toggle('error', isError);
  }

  // Schickt Werte an den Server und wirft einen Fehler mit lesbarem Text.
  async function send(card, method, path, values) {
    const body = new URLSearchParams({...values, base: card.dataset.base});
    let res;
    try {
      res = await fetch(card.dataset.url + path, {
        method,
        body,
        headers: {'HX-Request': 'true', ...JSON.parse(document.body.getAttribute('hx-headers'))},
        // Damit das Speichern einen Seitenwechsel übersteht; Browser erlauben
        // das nur für kleine Anfragen.
        keepalive: body.toString().length < 60000,
      });
    } catch {
      throw new Error('Nicht gespeichert: Server nicht erreichbar.');
    }
    if (res.ok) {
      const {id, base} = await res.json();
      card.dataset.note = id;
      card.dataset.base = base;
      return;
    }
    const reason = {
      401: 'Bitte in einem neuen Tab anmelden.',
      404: 'Die Notiz wurde inzwischen gelöscht.',
    }[res.status] ?? (await res.text()).trim();
    throw new Error('Nicht gespeichert: ' + reason);
  }

  // Führt Speichervorgänge einer Notiz nacheinander aus; jeder braucht den
  // Stand, den der vorige hinterlassen hat.
  function enqueue(card, job) {
    const state = stateOf(card);
    state.waiting++;
    state.queue = state.queue.then(async () => {
      try {
        await job(state);
        state.failed = false;
      } catch (err) {
        state.failed = true;
        showState(card, err.message, true);
      }
      state.waiting--;
      return !state.failed;
    });
    return state.queue;
  }

  function values(form) {
    return {title: form.elements.title.value, body: form.elements.body.value};
  }

  function isDirty(form) {
    const {saved} = stateOf(form);
    const now = values(form);
    const isEmptyNew = !form.dataset.note && !now.body.trim() && now.title.trim() === form.elements.title.defaultValue;
    return !isEmptyNew && (now.title !== saved.title || now.body !== saved.body);
  }

  // Speichert Offenes und meldet, ob alles gesichert ist.
  function flush(card) {
    const state = stateOf(card);
    if (!card.matches('form')) return state.queue;
    clearTimeout(state.timer);
    return enqueue(card, async () => {
      if (!isDirty(card)) return;
      const now = values(card);
      showState(card, 'Speichert …');
      const {note} = card.dataset;
      await send(card, note ? 'PUT' : 'POST', note ? '/' + note : '', now);
      state.saved = now;
      state.changed = true;
      showState(card, 'Gespeichert');
    });
  }

  // Lädt den Inhalt eines Widgets neu und behält die Stelle in der Liste.
  async function reload(card, url) {
    const target = card.parentElement;
    const scroll = target.querySelector('.notes')?.scrollTop;
    await htmx.ajax('GET', url, {target, swap: 'innerHTML'});
    const list = target.querySelector('.notes');
    if (list && scroll) list.scrollTop = scroll;
  }

  // Dieselbe Notiz kann in mehreren Widgets stehen: Nach einer Änderung die
  // übrigen auffrischen, außer dort wird gerade geschrieben.
  function reloadOthers(changedIn) {
    for (const card of document.querySelectorAll('.note-card')) {
      const busy = card.matches('form') && (isDirty(card) || card.contains(document.activeElement));
      if (card.parentElement !== changedIn && !busy) reload(card, card.dataset.self);
    }
  }

  // Zeigt nach dem Schreiben wieder die fertige Notiz.
  async function finish(form, stayIfFocused) {
    if (!await flush(form) || !form.isConnected) return;
    const state = stateOf(form);
    if (state.changed) {
      state.changed = false;
      reloadOthers(form.parentElement);
    }
    if (stayIfFocused && form.contains(document.activeElement)) return;
    const {note, url, self} = form.dataset;
    reload(form, note ? `${url}/${note}` : self);
  }

  // Anheften und Löschen ändern die Listen in anderen Widgets.
  document.addEventListener('htmx:afterRequest', (event) => {
    const {successful, target, requestConfig} = event.detail;
    if (successful && requestConfig.verb !== 'get' && target.querySelector('.note-card')) reloadOthers(target);
  });

  document.addEventListener('input', (event) => {
    const form = event.target.closest('.note-form');
    if (!form) return;
    const state = stateOf(form);
    clearTimeout(state.timer);
    state.timer = setTimeout(() => flush(form), SAVE_DELAY);
  });

  document.addEventListener('submit', (event) => {
    if (!event.target.matches('.note-form')) return;
    event.preventDefault();
    finish(event.target, false);
  });

  document.addEventListener('focusout', (event) => {
    const form = event.target.closest('.note-form');
    if (!form || form.contains(event.relatedTarget)) return;
    // Beim Wechsel in ein anderes Fenster bleibt das Formular offen.
    if (document.hasFocus()) finish(form, true);
    else flush(form);
  });

  // Knöpfe nehmen dem Textfeld weder Markierung noch Schreibmarke weg.
  document.addEventListener('mousedown', (event) => {
    if (event.target.closest('.note-form button')) event.preventDefault();
  });

  // Vor "Alle", "Schreiben", "Löschen" usw. erst sichern.
  document.addEventListener('htmx:confirm', (event) => {
    const card = event.detail.elt.closest('.note-card[data-url]');
    if (!card) return;
    event.preventDefault();
    flush(card).then((ok) => {
      // Nur ungesicherter Text hält auf, ein misslungener Haken nicht.
      if (!ok && card.matches('form')) return;
      if (stateOf(card).changed) reloadOthers(card.parentElement);
      event.detail.issueRequest(false);
    });
  });

  // Vor dem Ausblenden eines Widgets den Text darin sichern.
  document.addEventListener('htmx:confirm', (event) => {
    const box = event.detail.elt;
    if (!box.matches('[data-widget]') || box.checked) return;
    const form = document.querySelector(`#widget-${box.dataset.widget} .note-form`);
    if (!form) return;
    event.preventDefault();
    flush(form).then((ok) => {
      if (ok) event.detail.issueRequest(false);
      else box.checked = true;
    });
  });

  const openForms = () => [...document.querySelectorAll('.note-form')];

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) openForms().filter(isDirty).forEach(flush);
  });

  window.addEventListener('beforeunload', (event) => {
    for (const form of openForms().filter(isDirty)) {
      const {waiting, failed} = stateOf(form);
      // Ein einzelner Speichervorgang läuft auch nach dem Verlassen weiter.
      if (failed || waiting > 1) event.preventDefault();
      if (!waiting) flush(form);
    }
  });

  // ---- Fertige Notiz ------------------------------------------------------

  document.addEventListener('click', (event) => {
    const text = event.target.closest('.note-card > .markdown');
    if (!text || event.target.closest('a, input')) return;
    if (!getSelection().isCollapsed) return; // Text zum Kopieren markiert
    text.parentElement.querySelector('[data-edit]').click();
  });

  document.addEventListener('change', (event) => {
    const box = event.target;
    if (!box.matches('.note-card input[data-task]')) return;
    const card = box.closest('.note-card');
    const {checked} = box;
    enqueue(card, async () => {
      try {
        await send(card, 'PUT', `/${card.dataset.note}/task`, {task: box.dataset.task, checked: checked ? '1' : '0'});
        showState(card, '');
        reloadOthers(card.parentElement);
      } catch (err) {
        box.checked = !checked;
        throw err;
      }
    });
  });

  document.addEventListener('htmx:afterSettle', (event) => {
    const area = event.detail.target?.querySelector?.('.note-form textarea[autofocus]');
    if (!area) return;
    area.focus();
    area.setSelectionRange(area.value.length, area.value.length);
  });

  // ---- Werkzeugleiste -----------------------------------------------------

  const INLINE = {bold: '**', italic: '_', strike: '~~', mark: '=='};
  const LINE = {
    check: {is: /^\s*[-*+] +\[[ xX]\](?: |$)/, prefix: () => '- [ ] '},
    bullet: {is: /^\s*[-*+] +(?!\[[ xX]\](?: |$))/, prefix: () => '- '},
    number: {is: /^\s*\d+[.)] +/, prefix: (i) => `${i + 1}. `},
    heading: {is: /^\s*#{1,6} +/, prefix: () => '## '},
  };
  const PREFIX = /^\s*(?:(?:[-*+]|\d+[.)]) +(?:\[[ xX]\](?: +|$))?|#{1,6} +)/;

  const lineStart = (value, pos) => value.slice(0, pos).lastIndexOf('\n') + 1;

  // Ersetzt Text so, dass Strg+Z weiter funktioniert.
  function replace(area, start, end, text, selectFrom, selectTo = selectFrom) {
    const expected = area.value.slice(0, start) + text + area.value.slice(end);
    area.focus();
    area.setSelectionRange(start, end);
    document.execCommand(text ? 'insertText' : 'delete', false, text);
    if (area.value !== expected) {
      area.value = expected;
      area.dispatchEvent(new Event('input', {bubbles: true}));
    }
    area.setSelectionRange(selectFrom, selectTo);
  }

  // Setzt die Zeichen um Auswahl oder Wort, oder entfernt sie wieder. Mehrere
  // Zeilen werden einzeln behandelt, Listenzeichen bleiben außen vor.
  function formatInline(area, mark) {
    const {value} = area;
    const size = mark.length;
    let {selectionStart: start, selectionEnd: end} = area;
    const hadSelection = start !== end;
    if (!hadSelection) {
      const isWord = (char) => /[\p{L}\p{N}]/u.test(char ?? '');
      while (isWord(value[start - 1])) start--;
      while (isWord(value[end])) end++;
    }
    const isSurrounded = start >= size && value.slice(start - size, start) === mark && value.slice(end, end + size) === mark;
    if (start === end) {
      if (isSurrounded) replace(area, start - size, end + size, '', start - size);
      else replace(area, start, end, mark + mark, start + size);
      return;
    }
    if (isSurrounded) {
      start -= size;
      end += size;
    }

    const parts = value.slice(start, end).split('\n').map((line, i) => {
      const atLineStart = i > 0 || start === 0 || value[start - 1] === '\n';
      const prefix = (atLineStart && line.match(PREFIX)?.[0]) || '';
      const [, before, core, after] = line.slice(prefix.length).match(/^(\s*)(.*?)(\s*)$/);
      const active = core.length > 2 * size && core.startsWith(mark) && core.endsWith(mark);
      return {before: prefix + before, core, after, active};
    });
    const remove = parts.every((part) => !part.core || part.active);
    const text = parts.map(({before, core, after, active}) => {
      if (remove && active) core = core.slice(size, -size);
      else if (core && !active) core = mark + core + mark;
      return before + core + after;
    }).join('\n');
    replace(area, start, end, text, hadSelection ? start : start + text.length, start + text.length);
  }

  // Macht aus den berührten Zeilen eine Liste oder Überschrift, oder wieder
  // normalen Text.
  function formatLines(area, {is, prefix}) {
    const {value, selectionStart, selectionEnd} = area;
    const start = lineStart(value, selectionStart);
    let end = value.indexOf('\n', selectionEnd);
    if (end < 0) end = value.length;
    const lines = value.slice(start, end).split('\n');
    const used = lines.filter((line) => line.trim());
    const remove = used.length > 0 && used.every((line) => is.test(line));
    let count = 0;
    const text = lines.map((line) => {
      if (!line.trim() && lines.length > 1) return line;
      const plain = line.replace(PREFIX, '');
      return remove ? plain : prefix(count++) + plain;
    }).join('\n');
    if (selectionStart === selectionEnd) {
      const cursor = Math.max(start, selectionStart + text.length - (end - start));
      replace(area, start, end, text, cursor);
    } else {
      replace(area, start, end, text, start, start + text.length);
    }
  }

  function format(area, name) {
    if (INLINE[name]) formatInline(area, INLINE[name]);
    else formatLines(area, LINE[name]);
  }

  document.addEventListener('click', (event) => {
    const button = event.target.closest('.toolbar [data-format]');
    if (button) format(button.closest('form').elements.body, button.dataset.format);
  });

  // Enter führt eine Liste fort; in einem leeren Punkt beendet es sie.
  function continueList(area) {
    const {value, selectionStart: cursor, selectionEnd} = area;
    if (cursor !== selectionEnd) return false;
    const start = lineStart(value, cursor);
    let end = value.indexOf('\n', cursor);
    if (end < 0) end = value.length;
    const match = value.slice(start, end).match(/^(\s*)([-*+]|\d+[.)])( +)(\[[ xX]\](?: +|$))?(.*)$/);
    if (!match) return false;
    const [line, indent, bullet, space, task, text] = match;
    if (cursor < start + line.length - text.length) return false;
    if (!text.trim()) {
      // Die Leerzeile trennt den folgenden Text von der Liste.
      replace(area, start, end, '\n', start + 1);
      return true;
    }
    const next = bullet.replace(/\d+/, (number) => Number(number) + 1);
    const insert = '\n' + indent + next + space + (task ? '[ ] ' : '');
    replace(area, cursor, cursor, insert, cursor + insert.length);
    return true;
  }

  document.addEventListener('keydown', (event) => {
    if (!event.target.matches('.note-form textarea') || event.isComposing) return;
    const area = event.target;
    const plain = !event.ctrlKey && !event.metaKey && !event.altKey && !event.shiftKey;
    const shortcut = (event.ctrlKey || event.metaKey) && !event.altKey && {b: 'bold', i: 'italic'}[event.key.toLowerCase()];
    if (shortcut) {
      event.preventDefault();
      format(area, shortcut);
    } else if (event.key === 'Enter' && plain) {
      if (continueList(area)) event.preventDefault();
    } else if (event.key === 'Escape') {
      finish(area.form, false);
    }
  });
})();
