// Runs before the page is drawn, so a chosen theme never flashes.
const theme = localStorage.getItem("theme");
if (theme) document.documentElement.dataset.theme = theme;
