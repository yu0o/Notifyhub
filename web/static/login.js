(() => {
  const form = document.getElementById('login-form');
  const errBox = document.getElementById('login-error');
  const btn = form.querySelector('button');
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    errBox.textContent = '';
    btn.disabled = true;
    btn.textContent = '登录中…';
    try {
      const resp = await fetch('/api/login', {
        method: 'POST',
        credentials: 'same-origin',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({
          username: document.getElementById('username').value.trim(),
          password: document.getElementById('password').value
        })
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok) throw new Error(data.error || '登录失败');
      location.href = '/';
    } catch (err) {
      errBox.textContent = err.message || '登录失败';
      btn.disabled = false;
      btn.textContent = '进入面板';
    }
  });
})();
