"""Create the synthetic archive used by docs/USER_GUIDE.md (Python standard library only)."""
import argparse
import io
import tarfile
import datetime
import pathlib
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('--output', type=pathlib.Path, default=pathlib.Path('distlog-user-guide-demo.tar.gz'))
args = parser.parse_args()
target = args.output.expanduser().resolve()
target.parent.mkdir(parents=True, exist_ok=True)
files={}
start=datetime.datetime(2026,10,25,10,0,0)
for node,offset in [('node-a',0),('node-b',10)]:
    log=[]
    for i in range(180):
        t=(start+datetime.timedelta(seconds=i)).isoformat(sep=' ')
        text='[INFO] request completed latency_ms=12'
        if 55<=i<=65: text='[ERROR] journal commit timeout disk sdb write latency 4500ms'
        elif i%30==0: text='[WARN] slow disk write latency 750ms on /dev/sdb'
        log.append(f'{t} {text} trace_id=demo-{i//5:03d} node={node}')
    files[f'{node}/var/log/storage.log']='\n'.join(log)+'\n'
    io_lines=['Linux 5.15.0-generic ('+node+')  10/25/2026  _x86_64_ (8 CPU)','']
    for i in range(60):
        io_lines+=['Time: '+(start+datetime.timedelta(seconds=i)).strftime('%H:%M:%S'),
          'Device r/s w/s rkB/s wkB/s rrqm/s wrqm/s %rrqm %wrqm r_await w_await aqu-sz rareq-sz wareq-sz svctm %util']
        for disk in ['sda','sdb']:
            busy=95 if disk=='sdb' and 25<=i<=35 else 15+(i*7+offset)%35
            io_lines.append(f'{disk} 120 350 1024 4096 0 0 0 0 0.25 {20 if busy>90 else 0.45} 0.12 16 32 0.1 {busy}')
        io_lines+=['']
    files[f'{node}/var/log/iostat.log']='\n'.join(io_lines)
files['node-a/perf.txt']='ceph-osd;reactor;do_op;disk_write 420\nceph-osd;reactor;do_op;network_send 180\nfio;sys_write;vfs_write 280\nswapper;start_kernel;default_idle 120\n'
files['node-a/metrics.csv']='time,node,latency_ms,iops\n'+'\n'.join(f'{(start+datetime.timedelta(seconds=i)).isoformat()},node-a,{12+i%5},{100+i*2}' for i in range(20))+'\n'
with tarfile.open(target,'w:gz') as out:
    for name,text in files.items():
        data=text.encode(); info=tarfile.TarInfo(name);info.size=len(data);out.addfile(info,io.BytesIO(data))
from datetime import datetime, timezone
print(f"[{datetime.now(timezone.utc).isoformat(timespec='milliseconds')}] {target}")
