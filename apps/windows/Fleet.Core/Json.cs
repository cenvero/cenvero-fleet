// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Serialization;

namespace Fleet.Core;

/// <summary>Reads and writes the daemon's JSON, without reflection.</summary>
[JsonSourceGenerationOptions(PropertyNamingPolicy = JsonKnownNamingPolicy.SnakeCaseLower, DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull)]
[JsonSerializable(typeof(Api.Hello))]
[JsonSerializable(typeof(Api.Overview))]
[JsonSerializable(typeof(Api.Insights))]
[JsonSerializable(typeof(Api.ServerDetail))]
[JsonSerializable(typeof(Catalog))]
[JsonSerializable(typeof(JobRun))]
[JsonSerializable(typeof(JobResult))]
[JsonSerializable(typeof(JobList))]
[JsonSerializable(typeof(JobOrder))]
[JsonSerializable(typeof(JobPreview))]
[JsonSerializable(typeof(Step))]
[JsonSerializable(typeof(StepsEnd))]
[JsonSerializable(typeof(NewServer))]
[JsonSerializable(typeof(Api.History))]
[JsonSerializable(typeof(Api.Services))]
[JsonSerializable(typeof(Api.Exec))]
[JsonSerializable(typeof(Api.ExecRequest))]
[JsonSerializable(typeof(Api.Approvals))]
[JsonSerializable(typeof(Api.Decision))]
[JsonSerializable(typeof(Api.AlertChange))]
[JsonSerializable(typeof(Api.ServiceAction))]
[JsonSerializable(typeof(Api.Updates))]
[JsonSerializable(typeof(Api.Places))]
[JsonSerializable(typeof(Api.Folder))]
[JsonSerializable(typeof(Api.Preview))]
[JsonSerializable(typeof(Api.TextFile))]
[JsonSerializable(typeof(Api.Transfer))]
[JsonSerializable(typeof(Api.TerminalAnswer))]
[JsonSerializable(typeof(Api.RunAnswer))]
[JsonSerializable(typeof(Api.RunRequest), TypeInfoPropertyName = "FleetRunRequest")]
[JsonSerializable(typeof(Api.RunChunk))]
[JsonSerializable(typeof(Api.Run), TypeInfoPropertyName = "FleetRun")]
[JsonSerializable(typeof(Api.IdAnswer))]
[JsonSerializable(typeof(Api.Change))]
[JsonSerializable(typeof(Api.LogLines))]
[JsonSerializable(typeof(Api.LogEnd))]
[JsonSerializable(typeof(Api.ErrorAnswer))]
[JsonSerializable(typeof(Ansible.Status))]
[JsonSerializable(typeof(Ansible.Library))]
[JsonSerializable(typeof(Ansible.Run), TypeInfoPropertyName = "PlaybookRun")]
[JsonSerializable(typeof(Ansible.RunList))]
[JsonSerializable(typeof(Ansible.RunEvent))]
[JsonSerializable(typeof(Ansible.RunRequest), TypeInfoPropertyName = "PlaybookRunRequest")]
[JsonSerializable(typeof(Ansible.PathRequest))]
[JsonSerializable(typeof(Ansible.IdRequest))]
[JsonSerializable(typeof(Books.StepCatalog))]
[JsonSerializable(typeof(Books.StarterList))]
[JsonSerializable(typeof(Books.SecretList))]
[JsonSerializable(typeof(Books.Book))]
[JsonSerializable(typeof(Books.BookContent))]
[JsonSerializable(typeof(Books.BookSave))]
[JsonSerializable(typeof(Books.NewBook))]
[JsonSerializable(typeof(Books.FileRequest))]
[JsonSerializable(typeof(Books.FileAnswer))]
[JsonSerializable(typeof(Books.BookRunRequest))]
[JsonSerializable(typeof(Books.RunAnswer), TypeInfoPropertyName = "PlaybookAnswer")]
[JsonSerializable(typeof(ControllerState))]
[JsonSerializable(typeof(InstallerLine))]
public sealed partial class Json : JsonSerializerContext
{
    /// <summary>The value in text, or null when it is something else.</summary>
    public static T? Try<T>(string text, System.Text.Json.Serialization.Metadata.JsonTypeInfo<T> type) where T : class
    {
        try { return JsonSerializer.Deserialize(text, type); }
        catch (JsonException) { return null; }
    }
}
