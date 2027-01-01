//go:build measure || reader_smoke

package main

// Entirely synthetic examples shared by the isolated, web and installed
// Edge readers. No external resources, account identifiers or message data.
func paperSamples() []string {
	const receipt = `<style>
        body { width:100%; padding:0; margin:0 auto; background:#fff }
        table { border-spacing:0 } td { padding:0 }
        @media(max-width:500px) { .column { width:100%; min-width:100% } }
        </style>
        <div hidden>Hidden preview</div>
        <center><table width="100%" bgcolor="#ffffff"><tr><td align="center">
        <table class="column" width="720"><tr><td><table width="100%">
        <tr><td bgcolor="#222b37" style="color:white;padding:34px;height:240px">
        <strong>Order confirmation</strong></td></tr>
        <tr bgcolor="#302641"><td style="color:white;height:72px"><em>Summary</em></td></tr>
        <tr><td style="color:#151515;padding:24px"><p>Help and contact</p></td></tr>
        </table></td></tr></table></td></tr></table></center>
        <center style="font-size:12px;color:black">Contact information</center>`
	return []string{
		`<body style="padding:16px"><div style="width:82%;margin:auto;background:#222b37;color:white;height:210px"><strong>Statement</strong></div></body>`,
		receipt,
		`<style>table{border-collapse:collapse}</style>` + receipt,
	}
}
