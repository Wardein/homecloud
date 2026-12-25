// Fehler bei HTMX-Anfragen sichtbar machen, ohne Eingaben zu verlieren.
(() => {
  // Formulare zeigen den Fehler selbst an, einzelne Knöpfe ihr Widget.
  // Automatische Abfragen (Status, Nachladen) bleiben still.
  function container(config) {
    const form = config.elt.closest('form, .widget-menu');
    if (form) return form;
    return config.triggeringEvent?.type === 'click' ? config.elt.closest('.widget') : null;
  }

  function show(box, message) {
    clear(box);
    const p = document.createElement('p');
    p.className = 'error request-error';
    p.setAttribute('role', 'alert');
    p.textContent = message;
    box.prepend(p);
  }

  function clear(box) {
    box?.querySelector('.request-error')?.remove();
  }

  // Ein Schalter zeigt nach einem Fehler wieder den gespeicherten Stand.
  function resetSwitch(elt) {
    if (elt.matches('[role=switch]')) elt.checked = elt.defaultChecked;
  }

  document.addEventListener('htmx:beforeRequest', (event) => {
    clear(container(event.detail.requestConfig));
  });

  document.addEventListener('htmx:beforeSwap', (event) => {
    const {xhr, requestConfig} = event.detail;
    // 422 liefert das Formular samt Eingaben und Hinweis zurück.
    if (xhr.status < 400 || xhr.status === 422) return;
    const box = container(requestConfig);
    if (box) {
      event.detail.shouldSwap = false;
      resetSwitch(requestConfig.elt);
      show(box, xhr.responseText.trim() || 'Interner Fehler');
    }
  });

  document.addEventListener('htmx:sendError', (event) => {
    const box = container(event.detail.requestConfig);
    if (box) show(box, 'Server nicht erreichbar.');
    resetSwitch(event.detail.requestConfig.elt);
    // Live-Werte nicht als aktuell stehen lassen; die nächste Antwort ersetzt sie.
    if (event.detail.elt.matches('.system')) event.detail.elt.classList.add('offline');
  });
})();
