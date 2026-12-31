const root = new URL("./", import.meta.url);

Bun.serve({
  port: 18090,
  hostname: "127.0.0.1",
  fetch(req) {
    const name = new URL(req.url).pathname.replace(/^\/+/, "") || "sidebar-nav-prototype.html";
    const file = Bun.file(new URL(name, root));
    return new Response(file, { headers: { "Content-Type": "text/html; charset=utf-8" } });
  },
});
console.log("preview on http://127.0.0.1:18090/sidebar-nav-prototype.html");
