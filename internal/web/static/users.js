for (const button of document.querySelectorAll("[data-email-path]")) {
  const output = document.getElementById(button.getAttribute("aria-controls"));
  const showLabel = button.textContent;
  button.addEventListener("click", async () => {
    if (button.getAttribute("aria-expanded") === "true") {
      button.setAttribute("aria-expanded", "false");
      button.textContent = showLabel;
      output.textContent = "";
      return;
    }

    button.disabled = true;
    output.textContent = "";
    try {
      const response = await fetch(button.dataset.emailPath, {
        method: "POST",
        mode: "same-origin",
        redirect: "error",
      });
      if (!response.ok) throw new Error("Email unavailable");
      output.textContent = await response.text();
      button.setAttribute("aria-expanded", "true");
      button.textContent = button.dataset.emailHide;
    } catch {
      output.textContent = button.dataset.emailError;
    } finally {
      button.disabled = false;
    }
  });
}
