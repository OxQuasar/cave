// The same-origin start POST lands on a fresh document, not a form redirect.
const authorize = document.getElementById('chatgpt-authorize');
if (authorize) window.location.replace(authorize.href);
