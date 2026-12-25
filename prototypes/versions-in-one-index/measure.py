import pickle,collections,json,sqlite3,os,zlib,glob,sys
S=sys.argv[1]; revs=open(os.path.join(os.path.dirname(os.path.abspath(__file__)),'revisions.txt')).read().split(); V=len(revs)
def runs(sets):
    n=0;prev=set()
    for s in sets: n+=len(s-prev); prev=s
    return n
A_n=[];A_e=[];B_n=[];B_e=[];B_p=[];moves=0;mv=[];prevb=None;changed=[]
for v,h in enumerate(revs):
    N,E=pickle.load(open(f'{S}/d{v}.pkl','rb'))
    A_n.append({json.dumps({k:x for k,x in d.items() if k!='body'},sort_keys=True) for d in N}); A_e.append(set(E))
    cnt=collections.Counter(); sid={};st={}; bn=set(); pos=collections.defaultdict(list); bod={}
    for d in sorted(N,key=lambda d:(d['file_path'],d['start_line'],d['start_column'],d['id'])):
        k=(d['file_path'],d['kind'],d['qualified_name']); cnt[k]+=1; s=k+(cnt[k],); sid[d['id']]=s; st[d['id']]=d['start_line']
        bn.add((s,json.dumps({x:y for x,y in d.items() if x not in('id','start_line','end_line','start_column','end_column','body','file_path','kind','qualified_name','name') and y not in(None,'',0)},sort_keys=True)))
        pos[d['file_path']].append((s[1:],d['start_line'],d['end_line'],d['start_column'],d['end_column']))
        if d['body'] and d['kind'] in('function','method','struct','class','interface'): bod[s]=(d['kind'],d['name'],d['body'])
    be=set()
    for (a,b,k,m,l,c,p) in E:
        be.add((sid.get(a,('?',a)),sid.get(b,('?',b)),k,m,None if l is None else l-(st.get(a) or 0),c,p))
    B_n.append(bn);B_e.append(be);B_p.append({(f,repr(x)) for f,x in pos.items()})
    if prevb is not None:
        gone=collections.defaultdict(list);new=collections.defaultdict(list)
        for s,b in prevb.items():
            if s not in bod: gone[b].append(s)
        for s,b in bod.items():
            if s not in prevb: new[b].append(s)
        for b in gone:
            if len(gone[b])==1 and len(new.get(b,[]))==1 and gone[b][0][0]!=new[b][0][0]: moves+=1; mv.append((revs[v][:8],b[1],gone[b][0][0],new[b][0][0]))
        changed.append((sum(map(len,gone.values())),sum(map(len,new.values()))))
    prevb=bod
print('versions',V,'last: nodes',len(A_n[-1]),'edges',len(A_e[-1]))
for n,x in(('nodes as today',A_n),('edges as today',A_e),('nodes stable id',B_n),('edges stable id',B_e),('position lists/file',B_p)):
    print(f'{n:22} full copies {sum(map(len,x)):8} | one version {len(x[-1]):7} | min/max rows {runs(x):7} = {runs(x)/len(x[-1]):.2f}x')
def build(path,vs):
    if os.path.exists(path): os.remove(path)
    c=sqlite3.connect(path); c.executescript('''create table str(id integer primary key,s text unique);create table sym(id integer primary key,file int,kind int,q int,n int);
    create table nv(sym int,a int,b int,j text);create table pos(file int,a int,b int,p blob);create table e(s int,t int,k int,l int,c int,a int,b int,m text);''')
    ss={};sy={}
    def S_(x):
        if x not in ss: ss[x]=len(ss)+1
        return ss[x]
    def Y(x):
        if x not in sy: sy[x]=len(sy)+1
        return sy[x]
    def iv(sets):
        op={};out=[]
        for i,v in enumerate(vs):
            cur=sets[v]
            for r in [r for r in op if r not in cur]: out.append((r,op.pop(r),i))
            for r in cur:
                if r not in op: op[r]=i
        return out+[(r,a,None) for r,a in op.items()]
    c.executemany('insert into nv values(?,?,?,?)',[(Y(r[0]),a,b,r[1]) for r,a,b in iv(B_n)])
    c.executemany('insert into pos values(?,?,?,?)',[(S_(r[0]),a,b,zlib.compress(r[1].encode())) for r,a,b in iv(B_p)])
    c.executemany('insert into e values(?,?,?,?,?,?,?,?)',[(Y(r[0]),Y(r[1]),S_(r[2]),r[4],r[5],a,b,r[3]) for r,a,b in iv(B_e)])
    c.executemany('insert into sym values(?,?,?,?,?)',[(i,S_(k[0]),S_(k[1]),S_(k[2]) if len(k)>2 else None,k[3] if len(k)>3 else None) for k,i in sy.items()])
    c.executemany('insert into str values(?,?)',[(i,s) for s,i in ss.items()])
    c.executescript('create index e1 on e(s);create index e2 on e(t);create index n1 on nv(sym);create index s1 on sym(q);'); c.commit(); c.execute('vacuum'); 
    for i,v in enumerate(vs):
        assert c.execute('select count(*) from e where a<=? and (b is null or b>?)',(i,i)).fetchone()[0]==len(B_e[v])
        assert c.execute('select count(*) from nv where a<=? and (b is null or b>?)',(i,i)).fetchone()[0]==len(B_n[v])
    c.close(); return os.path.getsize(path)/1e6
print('prototype file: 1 version %.2f MB, all %d versions %.2f MB'%(build(S+'/one.db',[V-1]),V,build(S+'/all.db',list(range(V)))))
print('functions/types gone,new per step',changed); print('exact moves between files',moves); [print('  ',m) for m in mv[:12]]
