(function () {
  try {
    const t = localStorage.getItem("pulse-theme");
    if (t === "dark") {
      document.documentElement.classList.add("dark");
      document.documentElement.setAttribute("data-theme", "dark");
    }
  } catch (e) {}
})();
