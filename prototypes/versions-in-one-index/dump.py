import sqlite3,glob,sys,os,pickle,hashlib,re,collections
os.chdir(sys.argv[1]); nodes=[];edges=[];cache={}
def src(p):
    if p not in cache:
        try: cache[p]=open(p,errors='replace').read().split('\n')
        except Exception: cache[p]=[]
    return cache[p]
for f in sorted(glob.glob('.codegraph/codegraph-*.db')):
    if 'trace' in f: continue
    c=sqlite3.connect(f'file:{f}?mode=ro',uri=True); c.row_factory=sqlite3.Row
    for r in c.execute('select * from nodes'):
        d=dict(r); d.pop('updated_at',None)
        body=src(d['file_path'])[d['start_line']-1:d['end_line']] if d['kind']!='file' else []
        t=re.sub(r'\s+',' ',' '.join(body)); d['body']=hashlib.sha1(t.encode()).hexdigest() if len(body)>=3 else None
        nodes.append(d)
    for r in c.execute('select source,target,kind,metadata,line,col,provenance from edges'): edges.append(tuple(r))
pickle.dump((nodes,edges),open(sys.argv[2],'wb'))
