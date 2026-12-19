// Клиентские улучшения панели: серверный рендеринг и формы работают и без JavaScript.
(function () {
  function syncCheckType(select) {
    var form = select.form;
    if (!form) return;
    var blocks = form.querySelectorAll('[data-check-type]');
    if (!blocks.length) return;
    blocks.forEach(function (block) {
      block.hidden = block.getAttribute('data-check-type') !== select.value;
    });
  }

  document.querySelectorAll('form select[name="type"]').forEach(function (select) {
    if (!select.form || !select.form.querySelector('[data-check-type]')) return;
    select.addEventListener('change', function () { syncCheckType(select); });
    syncCheckType(select);
  });

  if (window.htmx && window.htmx.config) {
    window.htmx.config.allowEval = false;
  }
})();
