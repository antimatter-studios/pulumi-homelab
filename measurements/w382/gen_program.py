import sys
ch=sys.argv[1]
pad=ch*500000
out=['name: w382prog','runtime: yaml','resources:']
for i in range(40):
    out += [f'  t{i}:', '    type: w367:index:Thing', '    properties:', f'      v: "a{i}"', f'      pad: "{pad}"']
open('/home/chris/tmp/opencode/w382-prog/Pulumi.yaml','w').write('\n'.join(out)+'\n')
