const express=require("express");const app=express();app.use(express.json());
const api=express.Router({mergeParams:true}),items=express.Router();
app.get("/health",(q,r)=>r.json({ok:true}));
app.route("/things").get((q,r)=>r.json([])).post((q,r)=>{ if(q.body?.x){ r.status(201).json({x:1}) } else { r.status(400).end() } });
app.get(["/a","/b"],(q,r)=>r.end());app.get(/^\/re\d+$/,(q,r)=>r.end());app.all("/any",(q,r)=>r.end());
items.get("/:id",(q,r)=>r.json(q.params));items.delete("/:id",(q,r)=>r.end());items.get("/",(q,r)=>r.json([]));
api.use((q,r,n)=>n());api.use("/users/:user/items",items);app.use("/api/v1",api);
const sub=express();sub.get("/stats",(q,r)=>r.json({}));app.use("/admin",sub);
app.listen(process.env.PORT);
