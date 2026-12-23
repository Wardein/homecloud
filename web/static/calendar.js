// Terminformular: Verschiebt sich der Anfang, wandert das Ende mit.
(() => {
  const fields = (form) => ['start_date', 'start_time', 'end_date', 'end_time'].map((name) => form.elements[name]);

  // Gerechnet wird in UTC, damit die Zeitumstellung nichts verschiebt.
  const at = (date, time) => Date.parse(`${date.value}T${time.value || '00:00'}Z`);

  document.addEventListener('focusin', (event) => {
    const form = event.target.closest?.('.event-form');
    if (!form || !event.target.name.startsWith('start_')) return;
    const [startDate, startTime, endDate, endTime] = fields(form);
    form.dataset.length = at(endDate, endTime) - at(startDate, startTime);
  });

  document.addEventListener('change', (event) => {
    const form = event.target.closest?.('.event-form');
    if (!form || !event.target.name.startsWith('start_')) return;
    const [startDate, startTime, endDate, endTime] = fields(form);
    const end = at(startDate, startTime) + Math.max(0, Number(form.dataset.length));
    if (!(end < 8e15)) return; // Eingabe noch unvollständig
    const text = new Date(end).toISOString();
    endDate.value = text.slice(0, 10);
    endTime.value = text.slice(11, 16);
  });
})();
