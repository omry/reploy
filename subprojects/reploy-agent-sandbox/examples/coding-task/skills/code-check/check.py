import ast
import sys

ast.parse(open(sys.argv[1]).read())
print("ok")
