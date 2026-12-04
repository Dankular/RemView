using System.IO;
using System.Net.Http;
using System.Diagnostics;
using System.Net.Http.Headers;
using System.Security.Cryptography;
using System.Text.Json;
using System.Text.Json.Serialization;

namespace RemViewClient;

/// <summary>The node file written by `remview node enroll`: the hub, its pinned certificate and this node's credentials.</summary>
public sealed class NodeFile
{
    [JsonPropertyName("hub")] public string Hub { get; set; } = "";
    [JsonPropertyName("pin")] public string Pin { get; set; } = "";
    [JsonPropertyName("id")] public string Id { get; set; } = "";
    [JsonPropertyName("token")] public string Token { get; set; } = "";
    [JsonPropertyName("identity")] public string Identity { get; set; } = "";

    public static string DefaultPath
    {
        get
        {
            var env = Environment.GetEnvironmentVariable("REMVIEW_NODE");
            return !string.IsNullOrEmpty(env) ? env
                : Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.ApplicationData), "RemView", "node.json");
        }
    }

    public static NodeFile? Load(string path)
    {
        try { return JsonSerializer.Deserialize<NodeFile>(File.ReadAllText(path)); }
        catch { return null; }
    }

    public bool Complete => Hub != "" && Pin.Length == 64 && Id != "" && Token != "";
}

public sealed record HostEntry(
    [property: JsonPropertyName("id")] string Id,
    [property: JsonPropertyName("name")] string? Name,
    [property: JsonPropertyName("online")] bool Online)
{
    public string Title => string.IsNullOrEmpty(Name) ? Id : Name!;
    public string State => Online ? "online" : "offline";
}

sealed class Listing
{
    [JsonPropertyName("hosts")] public List<HostEntry> Hosts { get; set; } = new();
}

/// <summary>Talks to the hub over TLS, trusting only the certificate whose SHA-256 matches the pin.</summary>
public sealed class HubClient : IDisposable
{
    readonly HttpClient http;
    readonly NodeFile node;

    public HubClient(NodeFile node)
    {
        this.node = node;
        var handler = new HttpClientHandler
        {
            ServerCertificateCustomValidationCallback = (_, cert, _, _) =>
                cert != null && string.Equals(Convert.ToHexString(SHA256.HashData(cert.RawData)), node.Pin, StringComparison.OrdinalIgnoreCase),
        };
        http = new HttpClient(handler) { Timeout = TimeSpan.FromSeconds(8) };
    }

    public async Task<List<HostEntry>> ListAsync(CancellationToken ct = default)
    {
        using var req = new HttpRequestMessage(HttpMethod.Get, node.Hub.TrimEnd('/') + "/v1/nodes");
        req.Headers.Add("X-RemView-Device", node.Id);
        req.Headers.Authorization = new AuthenticationHeaderValue("Bearer", node.Token);
        using var resp = await http.SendAsync(req, ct);
        if (resp.StatusCode == System.Net.HttpStatusCode.Unauthorized)
            throw new InvalidOperationException("The hub no longer accepts this node (revoked?). Enroll again.");
        resp.EnsureSuccessStatusCode();
        var l = await JsonSerializer.DeserializeAsync<Listing>(await resp.Content.ReadAsStreamAsync(ct), cancellationToken: ct);
        return (l?.Hosts ?? new()).OrderByDescending(h => h.Online).ThenBy(h => h.Title, StringComparer.OrdinalIgnoreCase).ToList();
    }

    public void Dispose() => http.Dispose();
}

/// <summary>Finds the bundled runtime binaries and runs them.</summary>
public static class Runtime
{
    public static string Dir => AppContext.BaseDirectory;
    public static string Remview => Path.Combine(Dir, "remview.exe");
    public static string Player => Path.Combine(Dir, "remview-player.exe");

    public static string? Missing() =>
        !File.Exists(Remview) ? Remview : !File.Exists(Player) ? Player : null;

    public static ProcessStartInfo Start(IEnumerable<string> args, string nodePath)
    {
        var psi = new ProcessStartInfo(Remview)
        {
            UseShellExecute = false, CreateNoWindow = true,
            RedirectStandardOutput = true, RedirectStandardError = true, RedirectStandardInput = true,
            WorkingDirectory = Dir,
        };
        foreach (var a in args) psi.ArgumentList.Add(a);
        psi.Environment["REMVIEW_NODE"] = nodePath;
        return psi;
    }
}
