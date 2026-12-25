// Seite „Widgets“: verschieben und Größe ändern mit gridstack. Jede Änderung
// wird sofort gespeichert.
(() => {
  const element = document.querySelector('.grid-stack');
  const status = document.getElementById('save-status');

  const grid = GridStack.init({
    column: 12, // wie dashboard.Columns
    // Zusammen ergibt das dieselben Maße wie .grid in app.css:
    // 5rem Zeile + 1rem Abstand.
    cellHeight: '6rem',
    margin: '0.5rem',
    float: true, // Lücken sind erlaubt
    handle: '.widget-bar h2',
    alwaysShowResizeHandle: true,
  }, element);

  // Speichervorgänge laufen nacheinander, damit das letzte Layout gewinnt.
  let pending = Promise.resolve();

  async function save(layout) {
    status.textContent = 'Speichert …';
    status.classList.remove('error');
    try {
      const res = await fetch('/api/layout', {
        method: 'PUT',
        headers: {'Content-Type': 'application/json', 'X-CSRF-Token': element.dataset.csrf},
        body: JSON.stringify(layout),
      }).catch(() => { throw new Error('Server nicht erreichbar.'); });
      // Nur 204 heißt gespeichert; eine abgelaufene Sitzung führt zur Login-Seite.
      if (res.status !== 204) {
        throw new Error(res.redirected ? 'Bitte neu anmelden.' : await res.text());
      }
      status.textContent = 'Gespeichert';
      return true;
    } catch (err) {
      status.textContent = 'Nicht gespeichert: ' + err.message;
      status.classList.add('error');
      return false;
    }
  }

  grid.on('change', () => {
    const layout = grid.getGridItems().map((item) => {
      const {x, y, w, h} = item.gridstackNode;
      return {id: Number(item.dataset.id), x, y, w, h};
    });
    pending = pending.then(() => save(layout));
  });

  // Vor dem Verlassen der Seite das Speichern abwarten, sonst zeigt die
  // nächste noch das alte Layout. Nach einem Fehler bleibt die Meldung stehen,
  // ein zweiter Klick geht trotzdem weiter.
  let failedBefore = false;
  async function afterSave(leave) {
    if (await pending === false && !failedBefore) {
      failedBefore = true;
      return;
    }
    leave();
  }

  document.getElementById('done').addEventListener('click', (event) => {
    event.preventDefault();
    afterSave(() => { location.href = event.target.href; });
  });
  // Auch das Widget-Menü wartet: Es sucht freie Plätze im gespeicherten Layout.
  document.addEventListener('htmx:confirm', (event) => {
    if (!event.detail.elt.closest('.widget-menu, .widget-bar')) return;
    event.preventDefault();
    pending.then(() => event.detail.issueRequest(false));
  });

  // Das Menü ändert die Seite über HTMX; gridstack erfährt es hier.
  document.addEventListener('htmx:afterSettle', (event) => {
    if (event.detail.target?.id !== 'widget-menu') return;
    for (const node of [...grid.engine.nodes]) {
      if (!node.el.isConnected) grid.removeWidget(node.el, false);
    }
    for (const item of element.querySelectorAll('.grid-stack-item')) {
      if (item.gridstackNode || item.matches('.grid-stack-placeholder')) continue;
      grid.makeWidget(item);
      // Schmal steht das Menü über dem Raster und soll stehen bleiben.
      if (matchMedia('(min-width: 48rem)').matches) item.scrollIntoView({block: 'nearest', behavior: 'smooth'});
    }
  });
})();
