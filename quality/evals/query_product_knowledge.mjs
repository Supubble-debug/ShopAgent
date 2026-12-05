// Read-only local diagnostic, never calls a model or enables vectors.
const args=process.argv.slice(2);let productID='',query='',documentTitle='',documentID='';
while(args.length){const key=args.shift();if(key==='--document-title'&&args.length)documentTitle=args.shift();else if(key==='--document-id'&&args.length)documentID=args.shift();else if(key==='--product-id'&&args.length)productID=args.shift();else if(key==='--query'&&args.length)query=args.shift();else throw Error('usage: [--product-id ID] --query QUESTION');}
if(!query&&!documentTitle&&!documentID)throw Error('query_required');
const base='http://127.0.0.1:8080/api/v1';let token;
try{const login=await fetch(base+'/auth/login',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({username:process.env.EVAL_ADMIN_USERNAME??'admin',password:process.env.EVAL_ADMIN_PASSWORD??'admin123456'})});if(!login.ok)throw Error('local_login_failed');token=(await login.json()).token;
const response=await fetch(base+'/eval/rag',{method:'POST',headers:{Authorization:'Bearer '+token,'Content-Type':'application/json'},body:JSON.stringify({query,document_title:documentTitle,document_id:documentID,product_id:productID,top_k:3})});if(!response.ok)throw Error('http_'+response.status);console.log(JSON.stringify(await response.json(),null,2));
}finally{if(token)await fetch(base+'/auth/logout',{method:'POST',headers:{Authorization:'Bearer '+token,'Content-Type':'application/json'},body:'{}'});}
