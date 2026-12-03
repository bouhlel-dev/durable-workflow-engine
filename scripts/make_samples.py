import os
from reportlab.lib.pagesizes import A4
from reportlab.pdfgen import canvas
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.cidfonts import UnicodeCIDFont

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, "examples")
os.makedirs(OUT, exist_ok=True)
# HeiseiMin-W3 is an Adobe-Japan1 CID font, so the PDF carries real Japanese
# instead of a Chinese substitution. Rendering it needs poppler-data on the host.
pdfmetrics.registerFont(UnicodeCIDFont("HeiseiMin-W3"))

DOCS = {
    "sample-en.pdf": ("Helvetica", [
        ("Quarterly Operations Note", 18, 30),
        ("", 12, 12),
        ("The document pipeline ingests a PDF or an image, detects the language of the",
         12, 6),
        ("source text, runs optical character recognition and then translates the result",
         12, 6),
        ("into the remaining supported languages. A summarisation step closes the run.",
         12, 6),
        ("", 12, 12),
        ("Every step is durable. If a worker dies halfway through the translation, its",
         12, 6),
        ("lease expires, another worker reclaims the task and the run resumes from the",
         12, 6),
        ("last committed event instead of starting over. Side effects stay idempotent",
         12, 6),
        ("because each step carries a key derived from the run and step identifiers.",
         12, 6),
        ("", 12, 12),
        ("Retry the failed step from the dashboard to re-run only its downstream branch.",
         12, 6),
    ]),
    # Helvetica keeps these Latin accented characters, which is exactly what the
    # language detector looks for, so the sample proves detection rather than luck.
    "sample-fr.pdf": ("Helvetica", [
        ("Note de fonctionnement trimestrielle", 18, 30),
        ("", 12, 12),
        ("Le traitement de documents reçoit un PDF ou une image, détecte la langue du",
         12, 6),
        ("texte source, applique la reconnaissance optique de caractères, puis traduit le",
         12, 6),
        ("résultat dans les autres langues prises en charge. Une étape de synthèse",
         12, 6),
        ("termine l'exécution.",
         12, 6),
        ("", 12, 12),
        ("Chaque étape est durable. Si un ouvrier s'arrête au milieu d'une traduction, son",
         12, 6),
        ("baile expire, un autre ouvrier réclame la tâche et l'exécution reprend au",
         12, 6),
        ("dernier événement confirmé. Les effets de bord restent idempotents grâce à une",
         12, 6),
        ("clé dérivée de l'identifiant de l'exécution et de l'étape.",
         12, 6),
    ]),
    "sample-ja.pdf": ("HeiseiMin-W3", [
        ("四半期運用ノート", 18, 30),
        ("", 12, 12),
        ("文書パイプラインは PDF または画像を受け取り、原文の言語を自動で判別し、", 12, 6),
        ("文字認識を実行したうえで、残りの対応言語へ翻訳を行います。最後に要約", 12, 6),
        ("ステップが走って実行が完了します。", 12, 6),
        ("", 12, 12),
        ("各ステップは永続化されています。翻訳の途中でワーカーが停止しても、", 12, 6),
        ("リースの期限が切れた時点で別のワーカーがタスクを取り直し、確定した", 12, 6),
        ("最後のイベントから実行を再開します。副作用は、実行とステップの識別子", 12, 6),
        ("から導出した冪等性キーによって一度だけ適用されます。", 12, 6),
        ("", 12, 12),
        ("ダッシュボードから失敗したステップを再試行すると、後続の分岐だけを実行できます。", 12, 6),
    ]),
}

for name, (font, lines) in DOCS.items():
    path = os.path.join(OUT, name)
    c = canvas.Canvas(path, pagesize=A4)
    c.setTitle(os.path.splitext(name)[0])
    y = A4[1] - 90
    for text, size, gap in lines:
        if text:
            c.setFont(font, size)
            c.drawString(60, y, text)
        y -= size + gap
    c.save()
    print(name, os.path.getsize(path), "bytes")
