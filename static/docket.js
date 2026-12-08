// Ask the core page that frames this widget to open an item on the core calendar. The
// core checks the viewer's access when the page opens.
document.addEventListener("click", function (e) {
  var nav = e.target.closest("[data-navigate]");
  if (nav && window.parent !== window) {
    e.preventDefault();
    window.parent.postMessage({ type: "togavsu:navigate", page: nav.getAttribute("data-navigate") }, "*");
  }
});
